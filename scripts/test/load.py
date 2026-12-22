"""Measure the native window and daemon during transfers, with long histories and with no free slot.

Complements interface.py, which samples one completed job at rest. Uses synthetic loopback data only.
Run it alone: other windows and builds disturb resident memory and latency.
"""

import argparse
from contextlib import contextmanager
from http.client import HTTPConnection
from http.server import ThreadingHTTPServer
import json
import os
from pathlib import Path
import platform
import sqlite3
from statistics import median
import subprocess
import sys
import tempfile
import threading
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from interface import DESKTOP, Fixture as Files, channel, click, close_native, connect_native, eventually, job_at, measure, native_environment, snapshot, processes, wait_for_cleanup
from native import DIGEST, Origin, Runner, TOTAL, require
from tools.distribution import ROOT, gui_environment

LIMIT = 150_000_000
RESPONSE_LIMIT = 8 << 20
SUFFIX = '.exe' if sys.platform == 'win32' else ''


class Fixture(Files):
    def do_GET(self):
        if self.path == '/file/alpha':
            super().do_GET()
        elif self.path == '/small':
            self.send_response(200)
            self.send_header('Content-Length', '5')
            self.end_headers()
            self.wfile.write(b'alias')
        elif self.path == '/other':
            self.send_response(200)
            self.send_header('Content-Length', '5')
            self.end_headers()
            self.wfile.write(b'other')
        elif self.path == '/unavailable':
            self.send_error(503)
        elif self.path.startswith('/held-'):
            self.path = '/busy'
            Origin.do_GET(self)
        else:
            Origin.do_GET(self)


def revision(checkout):
    commit = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=checkout, text=True).strip()
    return dict(commit=commit, changed=bool(subprocess.check_output(['git', 'status', '--porcelain'], cwd=checkout)))


def build(folder, chosen):
    base = ['go', 'build', '-trimpath', '-mod=readonly', '-buildvcs=false', '-ldflags', '-s -w']
    files = {n: folder / (n + SUFFIX) for n in ('cli', 'daemon', 'native')}
    env = dict(os.environ, GOWORK='off', CGO_ENABLED='0')
    subprocess.run([*base, '-o', files['cli'], './cmd/jd2j'], check=True, cwd=ROOT, env=env)
    subprocess.run([*base, '-o', files['daemon'], './cmd/daemon'], check=True, cwd=ROOT, env=env)
    native = dict(gui_environment(), GOWORK='off', CGO_ENABLED='1')
    subprocess.run(
        [*base, '-tags', 'interface_probe', '-o', files['native'], './frontend/native'], check=True, cwd=ROOT, env=native
    )
    if 'wails' in chosen:
        files['wails'] = folder / ('wails' + SUFFIX)
        tags = 'production,release,interface_probe' + (',gtk3' if sys.platform == 'linux' else '')
        subprocess.run([*base, '-tags', tags, '-o', files['wails'], '.'], check=True, cwd=DESKTOP, env=gui_environment())
    return files


class Sampler:
    """Poll Core, window and children until stopped. The peak is the largest simultaneous sum."""

    def __init__(self, daemon, window, before=None):
        self.rows, self.error, self.done = [], None, threading.Event()
        self.pids, self.before = (daemon, window), before
        self.thread = threading.Thread(target=self.poll, daemon=True)

    def poll(self):
        try:
            while not self.done.is_set():
                self.rows.append(measure(self.before or {}, *self.pids, native=self.before is None))
                self.done.wait(0.05)
        except Exception as error:
            self.error = error

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *failure):
        self.done.set()
        self.thread.join(10)
        if not failure[0]:
            require(self.error is None and self.rows, f'sampling stopped: {self.error}')
            self.peak = max(self.rows, key=lambda r: r['rss'])


@contextmanager
def session(root, runner, binaries, label):
    folder = root / label
    folder.mkdir(mode=0o700)
    server = runner.server
    server.events.clear()
    for flag in (server.blocked, server.release, server.cancelled):
        flag.clear()
    try:
        with channel([binaries['daemon'], '-dir', folder, '-fixture-origin', runner.origin], folder, runner.env) as daemon:
            url = daemon.line()
            with channel([binaries['native'], url], folder, native_environment(runner)) as peer:
                require(peer.line() == 'ready', 'native start')
                yield folder, url, daemon, peer
            server.cancelled.set()
            daemon.send('stop')
            require(daemon.proc.wait(timeout=30) == 0, 'daemon exit')
    finally:
        server.release.set()
        server.cancelled.set()


class Remote:
    """A separate operator session, so requests do not consume the window's rate allowance."""

    def __init__(self, url, daemon):
        self.url, self.host = url, url.split('://')[1]
        self.token = None
        pair = self.call('pair', {})[1]
        self.token = pair['token']
        daemon.send('grant ' + pair['code'] + ' admin')
        require(daemon.line() == 'ok', 'operator grant')

    def call(self, path, body=None):
        headers = {'Origin': self.url}
        if self.token:
            headers['Authorization'] = 'Bearer ' + self.token
        if body is not None:
            headers.update({'Content-Type': 'application/json', 'X-JD2J': '1'})
        conn = HTTPConnection(self.host, timeout=60)
        try:
            start = time.perf_counter()
            conn.request('GET' if body is None else 'POST', '/v1/' + path, None if body is None else json.dumps(body), headers)
            response = conn.getresponse()
            data = response.read()
            elapsed = 1000 * (time.perf_counter() - start)
            require(response.status // 100 == 2, f'{path} returned {response.status}')
            self.size = len(data)
            return elapsed, json.loads(data)
        finally:
            conn.close()

    def add(self, origin, name, path=None, **extra):
        return self.call('jobs', dict(url=origin + (path or '/' + name), name=name, **extra))[1]

    def jobs(self):
        return {j['name']: j for j in self.call('jobs')[1]}


def seed(folder, count):
    """Clone the one genuinely completed row, changing only its identity, name and creation time."""
    db = sqlite3.connect(folder / '.jd2j/queue.db', timeout=30, isolation_level=None)
    try:
        columns = [r[1] for r in db.execute('PRAGMA table_info(jobs)')]
        row = dict(zip(columns, db.execute("SELECT * FROM jobs WHERE state='complete' AND name='sample.bin'").fetchone(), strict=True))
        db.execute('BEGIN IMMEDIATE')
        db.executemany(
            f'INSERT INTO jobs({",".join(columns)}) VALUES({",".join("?" * len(columns))})',
            [
                [dict(row, id=f'SEED{i:022d}', name=f'archive-{i:06d}.part01.rar', created=row['created'] + i)[c] for c in columns]
                for i in range(1, count)
            ],
        )
        db.execute('COMMIT')
    finally:
        db.close()


def first_job(peer, runner):
    click(peer, 'propose', file='sample.bin', url=runner.origin + '/small')
    click(peer, 'confirm')
    eventually(lambda: job_at(peer, 'sample.bin', 'complete'), 'sample transfer')


def cpu_seconds(pid):
    if sys.platform == 'win32':
        return None
    if sys.platform == 'linux':
        # ps reports whole seconds here. Fields 14 and 15 follow the parenthesised command name.
        fields = Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()
        return (int(fields[11]) + int(fields[12])) / os.sysconf('SC_CLK_TCK')
    raw = subprocess.check_output(['/bin/ps', '-o', 'time=', '-p', str(pid)], text=True).strip()
    total = 0.0
    for part in raw.replace('-', ':').split(':'):
        total = total * 60 + float(part)
    return total


def history(root, runner, binaries, count, trial):
    with session(root, runner, binaries, f'history-{count}-{trial}') as (folder, url, daemon, peer):
        code = connect_native(peer, daemon)
        first_job(peer, runner)
        if count > 1:
            seed(folder, count)
        pids = daemon.proc.pid, peer.proc.pid
        # No probe command runs while sampling: its JSON answer would inflate the window.
        with Sampler(*pids) as sampler:
            time.sleep(3)
            before = [cpu_seconds(p) for p in pids]
            start = time.monotonic()
            time.sleep(5)
            wall = time.monotonic() - start
            after = [cpu_seconds(p) for p in pids]
        settled = sampler.rows[-1]
        cpu = [None if b is None else round(100 * (a - b) / wall, 1) for a, b in zip(after, before)]
        state = snapshot(peer)
        connected = state['role'] == 'admin'
        record = dict(jobs=count, connected=connected, rows=len(state['jobs']), notice=state['notice'],
                      settled=settled['rss'], core=settled['core'], window=settled['window'], peak=sampler.peak['rss'],
                      cpu_core=cpu[0], cpu_window=cpu[1])
        remote = Remote(url, daemon)
        record['list_ms'] = round(median(remote.call('jobs')[0] for _ in range(5)), 1)
        record['list_bytes'] = remote.size
        require(connected == (record['list_bytes'] <= RESPONSE_LIMIT), 'unexpected connection state')
        if connected:
            require(record['rows'] == count and f'{count} 件' in state['title'], 'history not displayed')
            probe, refresh = [], []
            for _ in range(5):
                start = time.perf_counter()
                snapshot(peer)
                probe.append(1000 * (time.perf_counter() - start))
                start = time.perf_counter()
                click(peer, 'refresh')
                refresh.append(1000 * (time.perf_counter() - start))
            record.update(probe_ms=round(median(probe), 1), refresh_ms=round(median(refresh), 1))
            close_native(peer, daemon, code)
    start = time.perf_counter()
    with channel([binaries['daemon'], '-dir', folder], folder, runner.env) as daemon:
        require(daemon.line().startswith('http://127.0.0.1:'), 'daemon restart')
        record['restart_ms'] = round(1000 * (time.perf_counter() - start), 1)
        daemon.send('stop')
        require(daemon.proc.wait(timeout=30) == 0, 'daemon exit')
    return record


def startup(root, runner, binaries, trial):
    """Peak from window creation through pairing and one transfer, then settle."""
    folder = root / f'startup-{trial}'
    folder.mkdir(mode=0o700)
    with channel([binaries['daemon'], '-dir', folder, '-fixture-origin', runner.origin], folder, runner.env) as daemon:
        url = daemon.line()
        with channel([binaries['native'], url], folder, native_environment(runner)) as peer:
            with Sampler(daemon.proc.pid, peer.proc.pid) as sampler:
                require(peer.line() == 'ready', 'native start')
                code = connect_native(peer, daemon)
                first_job(peer, runner)
                time.sleep(2)
            close_native(peer, daemon, code)
        daemon.send('stop')
        require(daemon.proc.wait(timeout=30) == 0, 'daemon exit')
    return dict(peak=sampler.peak['rss'], settled=sampler.rows[-1]['rss'], samples=len(sampler.rows))


def move(remote, names):
    """Run twelve paced jobs to completion and return latencies, peak concurrency and duration."""
    latency, running, start = [], 0, time.monotonic()
    while True:
        elapsed, jobs = remote.call('jobs')
        states = [j['state'] for j in jobs if j['name'] in names]
        if all(s == 'complete' for s in states):
            break
        require('failed' not in states and time.monotonic() - start < 120, 'paced transfer')
        latency.append(elapsed)
        running = max(running, states.count('running'))
        time.sleep(0.1)
    require(running == 2, 'transfers did not overlap')
    return latency, running, time.monotonic() - start


def transfer(root, runner, binaries, trial):
    """Twelve paced 32 MiB files, two at a time, sampled from the last enqueue to the last completion."""
    names = [f'paced-{i}.bin' for i in range(12)]
    with session(root, runner, binaries, f'transfer-{trial}') as (folder, url, daemon, peer):
        code = connect_native(peer, daemon)
        remote = Remote(url, daemon)
        for name in names:
            remote.add(runner.origin, name, size=TOTAL, sha256=DIGEST, parts=2)
        with Sampler(daemon.proc.pid, peer.proc.pid) as sampler:
            latency, running, seconds = move(remote, names)
        eventually(lambda: all(job_at(peer, name, 'complete') for name in names), 'window did not show the transfers')
        require(snapshot(peer)['role'] == 'admin', 'window disconnected')
        wait_for_cleanup(folder)
        for name in names:
            runner.check(folder, name)
        close_native(peer, daemon, code)
        return dict(peak=sampler.peak['rss'], core=sampler.peak['core'], window=sampler.peak['window'],
                    samples=len(sampler.rows), seconds=round(seconds, 2), running=running,
                    list_ms=round(median(latency), 1), list_max_ms=round(max(latency), 1))


def wails(root, runner, binaries, count, trial, mode):
    """Measure the WebView shell with its completed page open. COUNT 0 means paced transfers instead of history."""
    label = f'wails-{mode}-{count}-{trial}'
    folder, profile = root / label, root / (label + '-profile')
    folder.mkdir(mode=0o700)
    env = dict(os.environ, JD2J_TEST_MODE=mode, JD2J_TEST_ORIGIN=runner.origin, JD2J_TEST_DIGEST=DIGEST,
               WEBVIEW2_USER_DATA_FOLDER=str(profile), XDG_DATA_HOME=str(profile / 'data'), XDG_CACHE_HOME=str(profile / 'cache'))
    before = processes()
    with channel([binaries['daemon'], '-dir', folder, '-fixture-origin', runner.origin], folder, runner.env) as daemon:
        url = daemon.line()
        with channel([binaries['wails'], url], folder, env, stderr=subprocess.DEVNULL) as peer:
            require(peer.line() == 'ready' and peer.line().startswith('size-'), 'WebView start')
            code = peer.line().removeprefix('pair-')
            daemon.grant(code)
            require(peer.line() == 'populated', 'WebView queue')
            remote = Remote(url, daemon)
            if count > 1:
                seed(folder, count)
            names = [f'paced-{i}.bin' for i in range(12)] if count == 0 else []
            for name in names:
                remote.add(runner.origin, name, size=TOTAL, sha256=DIGEST, parts=2)
            pids = daemon.proc.pid, peer.proc.pid
            with Sampler(*pids, before) as sampler:
                if names:
                    move(remote, names)
                else:
                    time.sleep(8)
            require(peer.proc.poll() is None, 'WebView exited')
            list_bytes = (remote.call('jobs'), remote.size)[1]
            # The page retries forever, so this proves only that its session was never closed.
            daemon.send('revoke ' + code)
            require(daemon.line() == 'ok', 'WebView session ended')
        daemon.send('stop')
        require(daemon.proc.wait(timeout=30) == 0, 'daemon exit')
    peak, last = sampler.peak, sampler.rows[-1]
    return dict(mode=mode, jobs=count or 13, transfers=len(names), list_bytes=list_bytes, peak=peak['rss'], core=peak['core'],
                window=peak['window'], helpers=peak['helpers'], settled=last['rss'], samples=len(sampler.rows))


def saturated(root, runner, binaries, trial):
    """Two transfers hold both slots. Queue and control others while nothing can start."""
    with session(root, runner, binaries, f'saturated-{trial}') as (folder, url, daemon, peer):
        code = connect_native(peer, daemon)
        remote = Remote(url, daemon)
        for i in range(2):
            remote.add(runner.origin, f'held-{i}.bin', f'/held-{i}', size=TOTAL, sha256=DIGEST)
        eventually(lambda: all(j['received'] >= 10 << 20 for j in remote.jobs().values()), 'slots not held')
        for i in range(100):
            remote.add(runner.origin, f'wait-{i:03d}.bin', '/small')
            time.sleep(0.04)
        time.sleep(1)
        jobs = remote.jobs()
        waiting = [j for n, j in jobs.items() if n.startswith('wait-')]
        require(len(waiting) == 100 and all(j['state'] == 'queued' and j['received'] == 0 for j in waiting), 'slot limit exceeded')
        times = dict(pause_queued=[], resume_queued=[], cancel_queued=[], pause_running=[])

        def control(job, action):
            time.sleep(0.05)
            return remote.call('control', dict(id=job['id'], action=action))[0]

        for job in waiting[:10]:
            times['pause_queued'].append(control(job, 'pause'))
            times['resume_queued'].append(control(job, 'resume'))
            times['cancel_queued'].append(control(job, 'cancel'))
        eventually(lambda: job_at(peer, 'wait-000.bin', 'cancelled'), 'window did not follow the queue')
        start = time.perf_counter()
        held = remote.jobs()['held-0.bin']
        times['pause_running'].append(control(held, 'pause'))
        eventually(lambda: remote.jobs()['held-0.bin']['state'] == 'paused', 'running transfer did not stop')
        stopped = 1000 * (time.perf_counter() - start)
        eventually(lambda: sum(j['state'] == 'complete' for j in remote.jobs().values()) == 90, 'freed slot was not reused', 60)
        require(remote.jobs()['held-1.bin']['state'] == 'running', 'other holder was disturbed')
        ended = [j['state'] for n, j in remote.jobs().items() if n.startswith('wait-')]
        require(sorted(ended) == ['cancelled'] * 10 + ['complete'] * 90, 'unexpected final states')
        require(snapshot(peer)['role'] == 'admin', 'window disconnected')
        close_native(peer, daemon, code)
        return dict({k: round(max(v), 1) for k, v in times.items()}, stopped_ms=round(stopped, 1),
                    completed=ended.count('complete'), cancelled=ended.count('cancelled'))


def guidance(root, runner, binaries):
    """Record what the window tells the user after each recoverable failure."""
    result = {}
    with session(root, runner, binaries, 'guidance') as (folder, url, daemon, peer):
        code = connect_native(peer, daemon)
        first_job(peer, runner)
        taken = click(peer, 'propose', file='sample.bin', url=runner.origin + '/other')
        if taken['review'].startswith('http'):
            taken = click(peer, 'confirm')
        result['name-collision'] = dict(notice=taken['notice'], jobs=[j['state'] for j in taken['jobs']])
        if snapshot(peer)['review'].startswith('http'):
            click(peer, 'discard')
        require('競合' in taken['notice'] and len(snapshot(peer)['jobs']) == 1, 'collision was accepted')
        require((folder / 'sample.bin').read_bytes() == b'alias', 'existing file changed')
        remote = Remote(url, daemon)
        for label, name, path, digest in [
            ('hash-mismatch', 'mismatch.bin', '/small', '0' * 64), ('retries-exhausted', 'retry.bin', '/unavailable', ''),
        ]:
            click(peer, 'propose', file=name, url=runner.origin + path, hash=digest)
            click(peer, 'confirm')
            eventually(lambda: job_at(peer, name, 'failed'), label, 90)
            state = snapshot(peer, job=name)
            job = remote.jobs()[name]
            require(not (folder / name).exists(), 'failed output published')
            result[label] = dict(selected=state['selected'], api_error=job.get('error'), retries=job['retries'])
        close_native(peer, daemon, code)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--trials', type=int, default=5)
    parser.add_argument('--history', default='1,100,1000,10000,37000,40000')
    parser.add_argument('--only', default='guidance,startup,transfer,saturated,history')
    parser.add_argument('--wails-mode', choices=('bench', 'wide'), default='bench', help='current or former larger window')
    options = parser.parse_args()
    counts = list(map(int, options.history.split(',')))
    chosen = options.only.split(',')
    result = dict(revision(ROOT), os=platform.system(), version=platform.release(), arch=platform.machine(), cpus=os.cpu_count(), limit=LIMIT)
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        binaries = build(root, chosen)
        with ThreadingHTTPServer(('127.0.0.1', 0), Fixture) as server:
            server.events, server.lock = [], threading.Lock()
            server.blocked, server.release, server.cancelled = (threading.Event() for _ in range(3))
            threading.Thread(target=server.serve_forever, daemon=True).start()
            runner = Runner(binaries['cli'], root, server)
            try:
                if 'guidance' in chosen:
                    result['guidance'] = guidance(root, runner, binaries)
                    print('load-guidance', json.dumps(result['guidance'], ensure_ascii=False), flush=True)
                for trial in range(options.trials):
                    for name, stage in (('startup', startup), ('transfer', transfer), ('saturated', saturated)):
                        if name in chosen:
                            row = stage(root, runner, binaries, trial)
                            result.setdefault(name, []).append(row)
                            print('load-' + name, trial + 1, json.dumps(row), flush=True)
                    if 'wails' in chosen:
                        for count in [0, *counts]:
                            row = wails(root, runner, binaries, count, trial, options.wails_mode)
                            result.setdefault('wails', []).append(row)
                            print('load-wails', trial + 1, json.dumps(row), flush=True)
                    if 'history' in chosen:
                        # Rotate the order so drift does not favour one size.
                        k = trial % len(counts)
                        for count in counts[k:] + counts[:k]:
                            row = history(root, runner, binaries, count, trial)
                            result.setdefault('history', []).append(row)
                            print('load-history', trial + 1, json.dumps(row, ensure_ascii=False), flush=True)
            finally:
                server.shutdown()
        result['load'] = os.getloadavg() if hasattr(os, 'getloadavg') else None
    print('load-metrics ' + json.dumps(result, ensure_ascii=False, separators=(',', ':')), flush=True)


if __name__ == '__main__':
    main()
