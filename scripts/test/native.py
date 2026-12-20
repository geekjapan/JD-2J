"""Exercise the built CLI against a synthetic origin with no JVM on its search path."""

import argparse
from contextlib import contextmanager
import hashlib
import http.server
import json
import os
import platform
import queue
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path

MIB = 1 << 20
BLOCK = bytes(range(256)) * 256
TOTAL = 32 * MIB
DIGEST = hashlib.sha256(BLOCK * (TOTAL // len(BLOCK))).hexdigest()
TAG = '"fixed-v1"'


def require(value, message):
    if not value:
        raise RuntimeError(message)


class Origin(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        srv = self.server
        match = re.fullmatch(r'bytes=(\d+)-(\d+)', self.headers.get('Range', ''))
        if not match:
            self.send_error(400)
            return
        start, last = map(int, match.groups())
        if last >= TOTAL or last < start or start % len(BLOCK) or (last + 1) % len(BLOCK):
            self.send_error(416)
            return
        if start and self.headers.get('If-Range') != TAG:
            self.send_error(412)
            return
        with srv.lock:
            srv.events.append((self.path, start, last, time.monotonic()))
        if self.path == '/pause' and start and not srv.release.is_set():
            srv.blocked.set()
            if not srv.release.wait(20):
                return
        self.send_response(206)
        self.send_header('Content-Length', str(last - start + 1))
        self.send_header('Content-Range', f'bytes {start}-{last}/{TOTAL}')
        self.send_header('ETag', TAG)
        self.end_headers()
        try:
            if self.path == '/busy' and start >= 10 * MIB:
                # Hold only the body while the packaged WebView opens and reads the live queue.
                self.wfile.flush()
                if not srv.cancelled.wait(240):
                    return
            for offset in range(start, last + 1, len(BLOCK)):
                if offset and self.path not in ('/pause', '/bulk'):
                    time.sleep(0.002)
                self.wfile.write(BLOCK)
        except (ConnectionError, OSError):
            if self.path not in ('/pause', '/busy'):
                raise


def windows_processes(worker=None):
    query = 'Get-CimInstance Win32_Process'
    if worker is not None:
        worker = int(worker)
        query += f' -Filter "ProcessId={worker} OR ParentProcessId={worker}"'
    cmd = (
        "$ErrorActionPreference='Stop'; " + query + ' | ForEach-Object { '
        '$born = if ($_.CreationDate) { $_.CreationDate.ToUniversalTime().Ticks } else { 0 }; '
        '"$($_.ProcessId) $($_.ParentProcessId) $([uint64]$_.WorkingSetSize) $born $($_.Name)" }'
    )
    output = subprocess.check_output(
        ['powershell.exe', '-NoProfile', '-NonInteractive', '-Command', cmd], timeout=30
    )
    table, created = {}, {}
    for line in output.decode(errors='replace').splitlines():
        fields = line.split(None, 4)
        require(len(fields) == 5 and all(f.isdigit() for f in fields[:4]), 'invalid process sample')
        pid, parent, size, born = map(int, fields[:4])
        require(pid not in table, 'duplicate process ID')
        table[pid] = (parent, size, fields[4].lower())
        created[pid] = born
    if worker is not None:
        require(created.get(worker), 'worker creation time unavailable')
    # Windows reuses PIDs. Only a strictly older child disproves the recorded parent.
    for pid, (parent, size, name) in table.items():
        if 0 < created[pid] < created.get(parent, 0):
            table[pid] = (None, size, name)
            if parent == worker:
                print('native-sample: excluded older process with reused parent ID', flush=True)
    return table


def memory(pid):
    if sys.platform == 'win32':
        rows = [(p, parent, size) for p, (parent, size, _) in windows_processes(pid).items()]
        scale = 1
    else:
        lines = subprocess.check_output(['/bin/ps', '-axo', 'pid=,ppid=,rss='], text=True)
        rows = [tuple(map(int, line.split())) for line in lines.splitlines() if line.strip()]
        scale = 1024
    require(not any(ppid == pid for _, ppid, _ in rows), 'native worker has child process')
    values = [rss * scale for current, _, rss in rows if current == pid]
    require(len(values) == 1 and values[0] > 0, 'cannot measure RSS')
    return values[0]


class Runner:
    def __init__(self, binary, root, server):
        self.bin = binary
        self.origin = f'http://127.0.0.1:{server.server_port}'
        self.server = server
        empty = root / 'empty'
        empty.mkdir()
        self.env = {k: os.environ[k] for k in ('SystemRoot', 'TEMP', 'TMP', 'TMPDIR') if k in os.environ}
        self.env.update(PATH=str(empty), HOME=str(root), USERPROFILE=str(root))
        require(shutil.which('java', path=str(empty)) is None, 'unexpected Java')
        for key in ['JAVA_HOME', 'JDK_HOME', 'CLASSPATH', 'LD_PRELOAD', 'DYLD_INSERT_LIBRARIES']:
            require(key not in self.env, 'unexpected environment')

    def cmd(self, folder, action, *args):
        options = ['-fixture-origin', self.origin] if action in ('get', 'run') else []
        return [str(self.bin), action, '-dir', str(folder), *options, *args]

    def call(self, folder, action, *args):
        data = subprocess.check_output(self.cmd(folder, action, *args), timeout=120, env=self.env, cwd=folder)
        return json.loads(data)

    def spawn(self, folder, *args):
        return subprocess.Popen(self.cmd(folder, 'run', *args), stdout=subprocess.PIPE, env=self.env, cwd=folder)

    def add(self, folder, name, parts=1):
        return self.call(
            folder,
            'add',
            '-name',
            name,
            '-parts',
            str(parts),
            '-size',
            str(TOTAL),
            '-sha256',
            DIGEST,
            self.origin + '/' + name,
        )

    def check(self, folder, name):
        with (folder / name).open('rb') as f:
            require(hashlib.file_digest(f, 'sha256').hexdigest() == DIGEST, 'wrong file digest')
        require(not list((folder / '.jd2j').glob('*.part')), 'stale stage')

    def pause(self, folder):
        job = self.add(folder, 'pause')
        proc = self.spawn(folder, job['id'])
        try:
            require(self.server.blocked.wait(30), 'no second range')
            active = self.call(folder, 'status', job['id'])
            require(active['state'] == 'running' and 0 < active['received'] < TOTAL, 'no checkpoint')
            self.call(folder, 'pause', job['id'])
            out, _ = proc.communicate(timeout=20)
            require(proc.returncode == 0 and json.loads(out)['state'] == 'paused', 'worker did not drain')
            paused = self.call(folder, 'status', job['id'])
            require(paused['state'] == 'paused' and paused['received'] == active['received'], 'pause not durable')
            require(not (folder / 'pause').exists(), 'premature publication')
        finally:
            self.server.release.set()
            if proc.poll() is None:
                proc.kill()
            proc.wait()
        self.call(folder, 'resume', job['id'])
        done = self.call(folder, 'run', job['id'])
        require(done['state'] == 'complete' and done['received'] == TOTAL, 'resume failed')
        require(self.call(folder, 'run', job['id']) == done, 'duplicate completion')
        self.check(folder, 'pause')
        requests = list(self.server.events)
        require(sum(start == 0 for _, start, _, _ in requests) == 1, 'restart downloaded prefix twice')
        require(any(start == paused['received'] for _, start, _, _ in requests), 'no resumed range')
        print('native-e2e: add pause restart resume verify duplicate-completion PASS', flush=True)

    def cancel(self, folder):
        job = self.add(folder, 'busy')
        proc = self.spawn(folder, job['id'])
        try:
            deadline = time.monotonic() + 30
            observed = []
            while time.monotonic() < deadline:
                row = self.call(folder, 'status', job['id'])
                require(row['state'] in ('queued', 'running'), 'unexpected state')
                observed.append(row['received'])
                if row['received'] >= 5 * MIB:
                    break
                time.sleep(0.005)
            require(max(observed) >= 5 * MIB, 'no concurrent progress')
            self.call(folder, 'cancel', job['id'])
            out, _ = proc.communicate(timeout=20)
            require(proc.returncode == 0 and json.loads(out)['state'] == 'cancelled', 'cancel not durable')
            require(
                not (folder / 'busy').exists() and not list((folder / '.jd2j').glob('*.part*')),
                'stale cancel output',
            )
        finally:
            self.server.cancelled.set()
            if proc.poll() is None:
                proc.kill()
            proc.wait()
        print('native-e2e: concurrent status and cancel PASS', flush=True)

    @contextmanager
    def worker(self, folder):
        line = queue.Queue()
        start = time.monotonic()
        proc = subprocess.Popen(
            self.cmd(folder, 'run', '-batch', '-connections', '2', '-jobs', '2'),
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            env=self.env,
            cwd=folder,
        )

        def read():
            for record in proc.stdout:
                line.put(record)
            line.put(b'')

        th = threading.Thread(target=read, daemon=True)
        th.start()
        try:
            require(json.loads(line.get(timeout=30)) == {'state': 'ready'}, 'not ready')
            ms = (time.monotonic() - start) * 1000
            time.sleep(2)
            rss = memory(proc.pid)
            require(proc.poll() is None, 'worker terminated during sampling')
            yield (proc, line), round(ms, 3), rss
            proc.stdin.close()
            require(proc.wait(timeout=10) == 0, 'worker shutdown failed')
        finally:
            if proc.poll() is None:
                proc.kill()
            proc.wait(timeout=10)
            th.join(timeout=3)
            proc.stdin.close()
            proc.stdout.close()

    def transfers(self, folder, names, worker):
        for name in names:
            self.add(folder, name)
        self.server.events.clear()
        proc, line = worker
        proc.stdin.write(b'run\n')
        proc.stdin.flush()
        seconds = json.loads(line.get(timeout=120))['elapsed_ns'] / 1e9
        require(seconds > 0, 'invalid duration')
        jobs = self.call(folder, 'list')
        for name in names:
            require(
                sum(j['name'] == name and j['state'] == 'complete' for j in jobs) == 1, 'transfer not complete'
            )
            self.check(folder, name)
        windows = []
        for name in names:
            spans = [(i, j, at) for path, i, j, at in self.server.events if path == '/' + name]
            require(
                [(i, j) for i, j, _ in spans] == [(i, i + MIB - 1) for i in range(0, TOTAL, MIB)],
                'range gap or overlap',
            )
            windows.append((spans[0][2], spans[-1][2]))
        require(max(w[0] for w in windows) < min(w[1] for w in windows), 'no concurrent transfers')
        return round(seconds, 6)

    def bench(self, base):
        seed = base / 'seed'
        seed.mkdir(mode=0o700)
        self.call(seed, 'list')
        result = {
            'os': platform.system(),
            'version': platform.release(),
            'arch': platform.machine(),
            'bytes': self.bin.stat().st_size,
            'cold': [],
            'warm': [],
        }
        for cycle in range(5):
            for profile in ['cold', 'warm']:
                with tempfile.TemporaryDirectory(dir=base) as work:
                    path = Path(work)
                    if profile == 'warm':
                        shutil.copytree(seed, path, dirs_exist_ok=True)
                    with self.worker(path) as (worker, ms, rss):
                        single = self.transfers(path, ['one'], worker)
                        parallel = self.transfers(path, ['two', 'three'], worker)
                    result[profile].append([ms, rss, single, parallel])
                    print('run', cycle + 1, profile, ms, rss, single, parallel, flush=True)
        with tempfile.TemporaryDirectory(dir=base) as work:
            with self.worker(Path(work)) as (worker, _, _):
                result['unpaced_s'] = self.transfers(Path(work), ['bulk'], worker)
        print('native-metrics ' + json.dumps(result, separators=(',', ':')), flush=True)


def verify_native(binary):
    symbols = subprocess.check_output(['go', 'tool', 'nm', str(binary)], text=True)
    require(re.search(r'\bmain\.main$', symbols, re.M), 'missing symbols')
    require(
        not re.search(
            r'\b(os\.startProcess|syscall\.(forkExec|StartProcess|Exec)|os/exec\.\(\*Cmd\)\.Start)$',
            symbols,
            re.M,
        ),
        'child process launcher linked',
    )
    meta = subprocess.check_output(['go', 'version', '-m', str(binary)], text=True)
    require('CGO_ENABLED=0' in meta, 'CGO in native binary')
    require(
        '/runtime/legacy.' not in symbols and '/bridge/jdownloader.' not in symbols, 'legacy bridge linked'
    )


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('binary', type=Path)
    parser.add_argument('--bench', action='store_true')
    args = parser.parse_args()
    exercise(args.binary.resolve(strict=True), args.bench)


def exercise(binary, bench=False):
    verify_native(binary)
    with (
        tempfile.TemporaryDirectory() as work,
        http.server.ThreadingHTTPServer(('127.0.0.1', 0), Origin) as server,
    ):
        root = Path(work)
        server.lock = threading.Lock()
        server.events = []
        server.release = threading.Event()
        server.blocked = threading.Event()
        server.cancelled = threading.Event()
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            driver = Runner(binary, root, server)
            pause = root / 'control'
            pause.mkdir(mode=0o700)
            driver.pause(pause)
            driver.cancel(pause)
            if bench:
                driver.bench(root)
        finally:
            server.shutdown()
            thread.join()


if __name__ == '__main__':
    main()
