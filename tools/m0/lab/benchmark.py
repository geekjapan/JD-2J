import json
import os
import platform
import re
import shutil
import subprocess
import threading
import time
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from guard import verify

TRIAL = Path('/work/trial')
JD = Path('/work/jd')
BLOCK = bytes(range(256)) * 256
BLOCKS = 512
SIZE = len(BLOCK) * BLOCKS
SHA = sha256(BLOCK * BLOCKS).hexdigest()
FILES = ['/sample-1-0.bin', '/sample-2-0.bin', '/sample-2-1.bin']


class Origin(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_HEAD(self):
        if self.path not in FILES or self.headers.get('Range'):
            self.send_error(400)
            self.server.events.append({'error': 'unexpected request'})
            return
        self.send_response(200)
        self.send_header('Content-Type', 'application/octet-stream')
        self.send_header('Content-Length', str(SIZE))
        self.end_headers()
        event = dict(method=self.command, path=self.path, start=time.monotonic_ns())
        if self.command == 'GET':
            for i in range(BLOCKS):
                if i:
                    time.sleep(0.002)
                self.wfile.write(BLOCK)
            event['bytes'] = SIZE
        event['end'] = time.monotonic_ns()
        self.server.events.append(event)

    do_GET = do_HEAD


def memory(root):
    pending, measured = {root}, {}
    while pending:
        pid = pending.pop()
        proc = Path('/proc') / str(pid)
        stat = (proc / 'smaps_rollup').read_text()
        measured[pid] = {name: int(re.search(rf'^{name}:\s+(\d+) kB', stat, re.M)[1]) for name in ['Rss', 'Pss']}
        for child in (proc / 'task').glob('*/children'):
            try:
                pending.update(int(p) for p in child.read_text().split() if int(p) not in measured)
            except FileNotFoundError:
                continue
    return measured


def validate(events):
    for path in FILES:
        requests = [e['method'] for e in events if e.get('path') == path]
        if requests != ['HEAD', 'GET'] or sha256((TRIAL / path[1:]).read_bytes()).hexdigest() != SHA:
            raise ValueError(f'failed HEAD/GET or digest for {path}: {requests}')
    parallel = [e for e in events if e['method'] == 'GET' and e['path'] in FILES[1:]]
    overlap = min(e['end'] for e in parallel) - max(e['start'] for e in parallel)
    if len(events) != 6 or overlap <= 0 or len(list(TRIAL.glob('*.bin*'))) != 3:
        raise ValueError('unexpected requests, file count or serial transfer')
    return overlap


def run(server, profile, sequence):
    server.events = []
    for item in [JD, Path('/work/home'), TRIAL]:
        if item.exists():
            shutil.rmtree(item)
        if item == TRIAL:
            item.mkdir()
        else:
            source = 'warm' if profile == 'warm' else 'clean'
            shutil.copytree(Path('/work') / source / item.name, item, symlinks=True)
    arg = 'seed' if profile == 'seed' else str(server.server_port)
    log = Path(f'/work/{profile}-{sequence}.log')
    startup = time.monotonic_ns()
    with log.open('xb') as stream:
        proc = subprocess.Popen(['java', 'Baseline', arg], cwd=JD, stdout=stream, stderr=stream)
        try:
            while not (TRIAL / 'ready').exists() or not (TRIAL / 'ready').stat().st_size:
                if proc.poll() is not None or time.monotonic_ns() - startup > 60_000_000_000:
                    raise RuntimeError('startup failed')
                time.sleep(0.005)
            elapsed = time.monotonic_ns() - startup
            hosts, warm = (TRIAL / 'ready').read_text().split()
            if int(hosts) <= 0 or (warm == 'true') != (profile == 'warm'):
                raise ValueError('unexpected registry or initial cache')
            time.sleep(2)
            tree = memory(proc.pid)
            (TRIAL / 'sampled').touch()
            if proc.wait(timeout=110) != 0 or not (TRIAL / 'complete').exists():
                raise RuntimeError('transfer or shutdown failed')
        except BaseException:
            if proc.poll() is None:
                proc.kill()
                proc.wait()
            shutil.copyfile(log, '/out/failed.log')
            raise
    cached = re.search(rb'@HostPluginController: loadFromCache took \d+ms for (\d+)', log.read_bytes())
    if bool(cached) != (profile == 'warm'):
        shutil.copyfile(log, '/out/failed.log')
        raise ValueError('unexpected cache reuse')
    if profile == 'seed':
        for item in (JD, Path('/work/home')):
            shutil.copytree(item, Path('/work/warm') / item.name, symlinks=True)
        return
    overlap = validate(server.events)
    return dict(
        trial=sequence,
        profile=profile,
        startup_ns=elapsed,
        hosts=int(hosts),
        cache_entries=int(cached[1]) if cached else 0,
        processes_kib=tree,
        transfer_ns=[int((TRIAL / f'elapsed-{i}').read_text()) for i in (1, 2)],
        overlap_ns=overlap,
        events=server.events,
        verified_files=len(FILES),
    )


def main():
    limits = verify()
    os.chdir('/work')
    for item in (JD, Path('/work/home')):
        shutil.copytree(item, Path('/work/clean') / item.name)
    jdk = subprocess.run(['java', '-version'], capture_output=True, text=True, check=True)
    version = next(line for line in jdk.stderr.splitlines() if 'version "' in line)
    result = dict(
        limits=limits,
        kernel=platform.release(),
        arch=platform.machine(),
        os=platform.freedesktop_os_release()['PRETTY_NAME'],
        jdk=version,
        revisions={'trunk': 54386, 'browser': 54386, 'MyJDownloaderClient': 54386, 'utils': 4860},
        size=SIZE,
        sha256=SHA,
        idle_seconds=2,
        samples=[],
    )
    with ThreadingHTTPServer(('127.0.0.1', 0), Origin) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            run(server, 'seed', 0)
            for i in range(1, 6):
                for profile in ('cold', 'warm'):
                    result['samples'].append(run(server, profile, i))
                    Path('/out/baseline.json').write_text(json.dumps(result, indent=2) + '\n')
                    print(profile, i, 'ok', flush=True)
        finally:
            server.shutdown()


if __name__ == '__main__':
    main()
