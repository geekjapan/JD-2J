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
import queue
import shutil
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
# Set just above measured peaks, OS WebView included. They catch growth and are not a size goal. See ADR 0008.
WAILS_LIMIT = dict(Darwin=300_000_000, Linux=750_000_000, Windows=450_000_000)
ENDED_ROWS = 50
SUFFIX = '.exe' if sys.platform == 'win32' else ''


class Fixture(Files):
    def do_GET(self):
        if self.path in ('/file/alpha', '/small', '/unavailable'):
            super().do_GET()
        elif self.path == '/other':
            self.send_response(200)
            self.send_header('Content-Length', '5')
            self.end_headers()
            self.wfile.write(b'other')
        elif self.path.startswith('/held-'):
            self.path = '/busy'
            Origin.do_GET(self)
        else:
            Origin.do_GET(self)


def revision(checkout):
    commit = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=checkout, text=True).strip()
    return dict(commit=commit, changed=bool(subprocess.check_output(['git', 'status', '--porcelain'], cwd=checkout)))


def build(folder, chosen, root=ROOT):
    folder.mkdir(exist_ok=True)
    base = ['go', 'build', '-trimpath', '-mod=readonly', '-buildvcs=false', '-ldflags', '-s -w']
    files = {n: folder / (n + SUFFIX) for n in ('cli', 'daemon', 'native')}
    env = dict(os.environ, GOWORK='off', CGO_ENABLED='0')
    subprocess.run([*base, '-o', files['cli'], './cmd/jd2j'], check=True, cwd=root, env=env)
    subprocess.run([*base, '-o', files['daemon'], './cmd/daemon'], check=True, cwd=root, env=env)
    native = dict(gui_environment(), GOWORK='off', CGO_ENABLED='1')
    subprocess.run(
        [*base, '-tags', 'interface_probe', '-o', files['native'], './frontend/native'], check=True, cwd=root, env=native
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

    def request(self, path, body=None):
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
            self.size = len(data)
            return response.status, elapsed, data
        finally:
            conn.close()

    def call(self, path, body=None, expected=None):
        status, elapsed, data = self.request(path, body)
        require(status == expected if expected else status // 100 == 2, f'{path} returned {status}')
        return elapsed, json.loads(data)

    def add(self, origin, name, path=None, **extra):
        return self.call('jobs', dict(url=origin + (path or '/' + name), name=name, **extra))[1]

    def jobs(self):
        return {j['name']: j for j in self.call('jobs')[1]}


def seed(folder, count):
    """Clone the one genuinely completed row, changing only its identity, name and times. The original stays the newest."""
    db = sqlite3.connect(folder / '.jd2j/queue.db', timeout=30, isolation_level=None)
    try:
        columns = [r[1] for r in db.execute('PRAGMA table_info(jobs)')]
        row = dict(zip(columns, db.execute("SELECT * FROM jobs WHERE state='complete' AND name='sample.bin'").fetchone(), strict=True))
        def clone(i):
            copy = dict(row, id=f'SEED{i:022d}', name=f'archive-{i:06d}.part01.rar', created=row['created'] + i)
            if row.get('finished'):
                copy['finished'] = row['finished'] - count + i
            return [copy[c] for c in columns]

        db.execute('BEGIN IMMEDIATE')
        db.executemany(f'INSERT INTO jobs({",".join(columns)}) VALUES({",".join("?" * len(columns))})', map(clone, range(1, count)))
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


def listed(cli, url, daemon, folder, env):
    """Return the number of jobs `remote list` prints, or None when the client gives up."""
    with channel([cli, 'remote', url], folder, env, stderr=subprocess.DEVNULL) as peer:
        daemon.grant(json.loads(peer.line())['code'])
        require(json.loads(peer.line()) == {'role': 'admin'}, 'no role')
        peer.send('list')
        try:
            jobs = json.loads(peer.line())
        except RuntimeError:
            return None
        peer.send('quit')
        require(peer.proc.wait(timeout=10) == 0, 'client exit')
        return len({j['id'] for j in jobs})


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
        record = dict(jobs=count, connected=connected, rows=len(state['jobs']), title=state['title'], notice=state['notice'],
                      settled=settled['rss'], core=settled['core'], window=settled['window'], peak=sampler.peak['rss'],
                      cpu_core=cpu[0], cpu_window=cpu[1])
        remote = Remote(url, daemon)
        # The window polls the bounded list. A daemon without it is polled for every job.
        polled = 'queue' if remote.request('queue')[0] == 200 else 'jobs'
        record['list_ms'] = round(median(remote.call(polled)[0] for _ in range(9)), 2)
        record.update(list_path=polled, list_bytes=remote.size)
        record['all_ms'] = round(median(remote.call('jobs')[0] for _ in range(3)), 1)
        record['all_bytes'] = remote.size
        record['cli_jobs'] = listed(binaries['cli'], url, daemon, folder, runner.env)
        if connected:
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
    record['restart_ms'] = round(median(restart(folder, runner, binaries) for _ in range(3)), 1)
    return record


def restart(folder, runner, binaries):
    start = time.perf_counter()
    with channel([binaries['daemon'], '-dir', folder], folder, runner.env) as daemon:
        require(daemon.line().startswith('http://127.0.0.1:'), 'daemon restart')
        elapsed = 1000 * (time.perf_counter() - start)
        daemon.send('stop')
        require(daemon.proc.wait(timeout=30) == 0, 'daemon exit')
    return elapsed


def first_reply(url, token, path):
    """Return the exact first JSON a released client would parse from PATH."""
    conn = HTTPConnection(url.split('://')[1], timeout=60)
    try:
        conn.request('GET', '/v1/' + path, headers={'Origin': url, 'Authorization': 'Bearer ' + token})
        response = conn.getresponse()
        require(response.status == 200, path + ' refused')
        return response.readline() if path == 'events' else response.read()
    finally:
        conn.close()


def mixed(root, runner, binaries, old, count):
    """Open a new window and client on the OLD daemon with COUNT finished jobs."""
    with session(root, runner, dict(binaries, daemon=old['daemon']), f'mixed-{count}') as (folder, url, daemon, peer):
        code = connect_native(peer, daemon)
        first_job(peer, runner)
        seed(folder, count)
        time.sleep(3)
        state = snapshot(peer)
        record = dict(jobs=count, connected=state['role'] == 'admin', rows=len(state['jobs']), title=state['title'], notice=state['notice'])
        errors = root / f'mixed-{count}.txt'
        with errors.open('w', encoding='utf-8') as sink, channel([binaries['cli'], 'remote', url], folder, runner.env, stderr=sink) as remote:
            daemon.grant(json.loads(remote.line())['code'])
            require(json.loads(remote.line()) == {'role': 'admin'}, 'no role')
            try:
                record['cli_jobs'] = len(remote.command('list'))
                remote.send('next')
                record['settings'] = 'settings' in remote.command('settings')
                remote.send('quit')
                record['cli_exit'] = remote.proc.wait(timeout=10)
            except RuntimeError:
                record['cli_exit'] = remote.proc.wait(timeout=10)
        record['cli_notice'] = errors.read_text(encoding='utf-8').strip()
        if record['connected']:
            # The window must still act on jobs, not merely stay open.
            remote = Remote(url, daemon)
            remote.add(runner.origin, 'last.bin', '/small')
            eventually(lambda: job_at(peer, 'last.bin', 'complete'), 'window stopped following the old daemon')
            close_native(peer, daemon, code)
    return record


def released(root, runner, binaries, old, count):
    """Compare both daemons on one queue, then let the OLD client control the migrated copy."""
    (root / 'old-home').mkdir()
    before = Runner(old['cli'], root / 'old-home', runner.server)
    source = root / 'released-old'
    source.mkdir(mode=0o700)
    jobs = {state: before.add(source, state + '&.bin') for state in ('complete', 'cancelled', 'paused', 'failed')}
    before.call(source, 'cancel', jobs['cancelled']['id'])
    before.call(source, 'pause', jobs['paused']['id'])
    db = sqlite3.connect(source / '.jd2j/queue.db')
    db.execute("UPDATE jobs SET state='failed',failure='HTTP 404' WHERE id=?", [jobs['failed']['id']])
    db.execute("UPDATE jobs SET state='complete',name='sample.bin',sha=expected,total=size WHERE id=?", [jobs['complete']['id']])
    db.commit()
    db.close()
    seed(source, count)
    migrated = root / 'released-new'
    shutil.copytree(source, migrated)
    replies, record = [], dict(jobs=count + 3)
    for folder, daemon_file in ((source, old['daemon']), (migrated, binaries['daemon'])):
        start = time.perf_counter()
        with channel([daemon_file, '-dir', folder], folder, runner.env) as daemon:
            url = daemon.line()
            record['first_open_ms'] = round(1000 * (time.perf_counter() - start), 1)
            remote = Remote(url, daemon)
            replies.append([first_reply(url, remote.token, path) for path in ('jobs', 'events')])
            daemon.send('stop')
            require(daemon.proc.wait(timeout=30) == 0, 'daemon exit')
    record['bytes'] = [len(reply) for reply in replies[0]]
    record['same_jobs'], record['same_events'] = (a == b for a, b in zip(*replies))
    listed_before = before.call(source, 'list')
    record['old_list'] = before.call(migrated, 'list') == listed_before and len(listed_before) == count + 3
    record['old_cancel'] = before.call(migrated, 'cancel', jobs['paused']['id'])['state'] == 'cancelled'
    with channel([binaries['daemon'], '-dir', migrated], migrated, runner.env) as daemon:
        remote = Remote(daemon.line(), daemon)
        status, _, data = remote.request('queue')
        page = json.loads(data)
        # Cancelling through the old release must count and order like any other end.
        record['seen_after'] = status == 200 and [j['id'] for j in page['jobs'][:2]] == [jobs['failed']['id'], jobs['paused']['id']] \
            and page['counts']['complete'] == count and page['counts']['cancelled'] == 2
        daemon.send('stop')
        require(daemon.proc.wait(timeout=30) == 0, 'daemon exit')
    return record


def compatible(root, runner, binaries, old):
    result = dict(mixed=[mixed(root, runner, binaries, old, count) for count in (37400, 40000)], released=released(root, runner, binaries, old, 100000))
    with session(root, runner, dict(binaries, native=old['native']), 'old-window') as (folder, url, daemon, peer):
        code = connect_native(peer, daemon)
        first_job(peer, runner)
        seed(folder, 1000)
        eventually(lambda: len(snapshot(peer)['jobs']) == 1000, 'old window lost the list of the new daemon')
        close_native(peer, daemon, code)
        result['old_window_rows'] = 1000
    if 'wails' in binaries:
        result['page'] = wails(root, runner, dict(binaries, daemon=old['daemon']), 1000, 'old', 'bench')
    return result


def misfits(found):
    problems = []
    for r in found['mixed']:
        advised = '更新' in r['notice'] and 'update the daemon' in r['cli_notice']
        for name, ok in (
            ('window connected', r['connected']), ('total in title', f"{r['jobs']} 件" in r['title']), ('rows', r['rows'] == ENDED_ROWS),
            ('remote list complete', r.get('cli_jobs') == r['jobs']), ('remote connected', r.get('settings') and r['cli_exit'] == 0),
            ('advice', advised == (r['jobs'] == 40000)),
        ):
            if not ok:
                problems.append(f"old daemon {r['jobs']}: {name}")
    if not found.get('page', {}).get('live', True):
        problems.append('old daemon: page stopped')
    return problems + [f'released: {k}' for k, v in found['released'].items() if v is False]


def judge(result):
    """List every peak above its limit and every way a longer history costs more."""
    problems = []
    for stage, limit in (('startup', LIMIT), ('transfer', LIMIT), ('wails', WAILS_LIMIT[result['os']])):
        for r in result.get(stage, []):
            if r['peak'] > limit:
                problems.append(f"{stage} peak {r['peak']} above {limit}")
    rows = result.get('history', [])
    for r in rows:
        shown = min(r['jobs'], ENDED_ROWS)
        for name, ok in (
            ('window connected', r['connected']),
            (f'{shown} rows', r['rows'] == shown),
            ('total in title', f"{r['jobs']} 件" in r['title']),
            ('peak within limit', r['peak'] <= LIMIT),
            ('remote list complete', r['cli_jobs'] == r['jobs']),
        ):
            if not ok:
                problems.append(f"history {r['jobs']}: {name}")
    for stage, bound in (('history', lambda base: base + 5_000_000), ('wails', lambda base: 1.1 * base)):
        samples = [r for r in result.get(stage, []) if not r.get('transfers')]
        base = [r for r in samples if r['jobs'] == 1000]
        if not base:
            continue
        for count in sorted({r['jobs'] for r in samples} - {1000}):
            group = [r for r in samples if r['jobs'] == count]
            allowed = bound(median(r['peak'] for r in base))
            if max(r['peak'] for r in group) > allowed:
                problems.append(f"{stage} {count}: peak {max(r['peak'] for r in group)} above {allowed:.0f}")
            for key in ('list_ms', 'restart_ms') if stage == 'history' else ():
                here, there = (median(r[key] for r in g) for g in (group, base))
                if count > 1000 and here > 3 * there:
                    problems.append(f'{stage} {count}: {key} {here} against {there}')
    if 'compatible' in result:
        problems += misfits(result['compatible'])
    return problems + [f"wails {r['jobs']}: list stopped" for r in result.get('wails', []) if not r['live']]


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


def paced(url, daemon, origin):
    """Register twelve jobs from a session of its own. Added to the polling in move, they exceed 30 requests a second."""
    remote, names = Remote(url, daemon), [f'paced-{i}.bin' for i in range(12)]
    for name in names:
        remote.add(origin, name, size=TOTAL, sha256=DIGEST, parts=2)
    return names


def move(remote, names):
    """Run twelve paced jobs to completion and return latencies, peak concurrency and duration.

    Windows and pages follow the bounded queue. Released clients and `remote list` still read every job.
    """
    latency, running, start = dict(queue=[], jobs=[]), 0, time.monotonic()
    while True:
        elapsed, window = remote.call('queue')
        every = remote.call('jobs')[0]
        states = [j['state'] for j in window['jobs'] if j['name'] in names]
        if all(s == 'complete' for s in states):
            break
        require('failed' not in states and time.monotonic() - start < 120, 'paced transfer')
        latency['queue'].append(elapsed)
        latency['jobs'].append(every)
        running = max(running, states.count('running'))
        time.sleep(0.1)
    require(running == 2, 'transfers did not overlap')
    return latency, running, time.monotonic() - start


def transfer(root, runner, binaries, trial):
    """Twelve paced 32 MiB files, two at a time, sampled from the last enqueue to the last completion."""
    with session(root, runner, binaries, f'transfer-{trial}') as (folder, url, daemon, peer):
        code = connect_native(peer, daemon)
        remote = Remote(url, daemon)
        names = paced(url, daemon, runner.origin)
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
                    list_ms=round(median(latency['queue']), 1), list_max_ms=round(max(latency['queue']), 1),
                    all_ms=round(median(latency['jobs']), 1), all_max_ms=round(max(latency['jobs']), 1))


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
            names = paced(url, daemon, runner.origin) if count == 0 else []
            pids = daemon.proc.pid, peer.proc.pid
            with Sampler(*pids, before) as sampler:
                if names:
                    move(remote, names)
                else:
                    time.sleep(8)
            require(peer.proc.poll() is None, 'WebView exited')
            list_bytes = (remote.call('jobs'), remote.size)[1]
            # The page names this job once it draws it, then opens an older page and comes back.
            remote.add(runner.origin, 'last.bin', '/small')
            try:
                live = [peer.line(), peer.line()] == ['drawn-last', 'paged']
            except (RuntimeError, queue.Empty):
                live = False
            daemon.send('revoke ' + code)
            require(daemon.line() == 'ok', 'WebView session ended')
        daemon.send('stop')
        require(daemon.proc.wait(timeout=30) == 0, 'daemon exit')
    peak, last = sampler.peak, sampler.rows[-1]
    return dict(mode=mode, jobs=count or 13, transfers=len(names), live=live, list_bytes=list_bytes, peak=peak['rss'], core=peak['core'],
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


def distinct(rows, field, words):
    """Each failure must name its own cause. Shared text would leave the user guessing."""
    texts = {label: row[field] for label, row in rows.items()}
    require(all(isinstance(t, str) and t for t in texts.values()) and len(set(texts.values())) == len(texts),
            f'{field} does not separate the failures {texts}')
    for label, word in words.items():
        require(word in texts[label], f'{field} does not explain {label}: {texts[label]}')


def refuse(args, folder, env):
    done = subprocess.run(args, cwd=folder, env=env, capture_output=True, text=True, encoding='utf-8', timeout=60)
    require(done.returncode == 1, f'expected a failure, exit {done.returncode}')
    return done.stderr.strip()


def guidance(root, runner, binaries):
    """Record what the window, the API and the CLI say after each recoverable failure, then judge it."""
    collision, mismatch, exhausted = 'name-collision', 'hash-mismatch', 'retries-exhausted'
    changed = 'changed-on-disk'
    cases = [(mismatch, 'mismatch.bin', '/small', '0' * 64), (exhausted, 'retry.bin', '/unavailable', '')]
    result = {label: {} for label in (collision, mismatch, exhausted)}
    with session(root, runner, binaries, 'guidance') as (folder, url, daemon, peer):
        code = connect_native(peer, daemon)
        first_job(peer, runner)
        taken = click(peer, 'propose', file='sample.bin', url=runner.origin + '/other')
        if taken['review'].startswith('http'):
            taken = click(peer, 'confirm')
        if snapshot(peer)['review'].startswith('http'):
            click(peer, 'discard')
        require(len(snapshot(peer)['jobs']) == 1, 'collision was accepted')
        require((folder / 'sample.bin').read_bytes() == b'alias', 'existing file changed')
        remote = Remote(url, daemon)
        rejected = remote.call('jobs', dict(url=runner.origin + '/other', name='sample.bin'), expected=409)[1]
        result[collision].update(window=taken['notice'], api=rejected.get('reason'))
        for label, name, path, digest in cases:
            click(peer, 'propose', file=name, url=runner.origin + path, hash=digest)
            click(peer, 'confirm')
            eventually(lambda: job_at(peer, name, 'failed'), label, 90)
            state = snapshot(peer, job=name)
            job = remote.jobs()[name]
            require(not (folder / name).exists(), 'failed output published')
            result[label].update(window=state['selected'], api=job.get('error'), retries=job['retries'])
        # Nothing to compare with was given here, so only the change on disk can explain the failure.
        click(peer, 'propose', file='changed.bin', url=runner.origin + '/held-changed', hash='')
        click(peer, 'confirm')
        eventually(lambda: remote.jobs()['changed.bin']['received'] >= 10 << 20, changed)
        with open(folder / '.jd2j' / (remote.jobs()['changed.bin']['id'] + '.part'), 'r+b') as part:
            part.write(b'changed')
        runner.server.cancelled.set()
        eventually(lambda: job_at(peer, 'changed.bin', 'failed'), changed, 90)
        require(not (folder / 'changed.bin').exists(), 'changed output published')
        result[changed] = dict(window=snapshot(peer, job='changed.bin')['selected'], api=remote.jobs()['changed.bin'].get('error'))
        with channel([binaries['cli'], 'remote', url], folder, runner.env, stderr=subprocess.PIPE) as terminal:
            daemon.grant(json.loads(terminal.line())['code'])
            require(json.loads(terminal.line())['role'] == 'admin', 'remote role')
            jobs = {j['name']: j for j in terminal.command('list')}
            for label, name, *_ in cases:
                result[label]['remote'] = jobs[name].get('error')
            terminal.send('add ' + json.dumps(dict(url=runner.origin + '/other', name='sample.bin')))
            require(terminal.proc.wait(timeout=20) == 1, 'remote accepted a collision')
            result[collision]['remote'] = terminal.proc.stderr.read().strip()
            terminal.proc.stderr.close()
        close_native(peer, daemon, code)
    direct = root / 'guidance-cli'
    direct.mkdir(mode=0o700)
    runner.call(direct, 'get', '-name', 'sample.bin', runner.origin + '/small')
    for label, name, path, digest in [(collision, 'sample.bin', '/other', ''), *cases]:
        result[label]['cli'] = refuse(runner.cmd(direct, 'get', '-name', name, '-sha256', digest, runner.origin + path), direct, runner.env)
    # A database written by a later release, in both journal modes it might choose.
    file = direct / '.jd2j/queue.db'
    for mode in ('delete', 'wal'):
        db = sqlite3.connect(file)
        db.execute('PRAGMA user_version=99')
        db.execute('PRAGMA journal_mode=' + mode)
        db.commit()
        db.close()
        before = file.read_bytes()
        newer = dict(cli=refuse(runner.cmd(direct, 'list'), direct, runner.env),
                     daemon=refuse([str(binaries['daemon']), '-dir', str(direct)], direct, runner.env),
                     unchanged=file.read_bytes() == before)
        result['newer-database-' + mode] = newer
    print('load-guidance', json.dumps(result, ensure_ascii=False), flush=True)
    failures = {label: result[label] for label in (collision, mismatch, exhausted)}
    distinct(failures, 'window', {collision: '別の保存名', mismatch: 'ハッシュ', exhausted: '再試行'})
    distinct(failures, 'api', {})
    require(result[changed]['api'] == 'integrity' and '変更' in result[changed]['window'],
            f'changed file not explained {result[changed]}')
    distinct(failures, 'remote', {collision: 'another name'})
    distinct(failures, 'cli', {collision: 'another -name', mismatch: '-sha256', exhausted: 'retries'})
    for mode in ('delete', 'wal'):
        newer = result['newer-database-' + mode]
        require(newer['unchanged'] and all('newer' in newer[k] and 'backup' in newer[k] for k in ('cli', 'daemon')),
                f'newer database not explained or changed {newer}')
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--trials', type=int, default=5)
    parser.add_argument('--history', default='1000,10000,37500,40000,100000')
    parser.add_argument('--only', default='guidance,startup,transfer,saturated,history')
    parser.add_argument('--wails-mode', choices=('bench', 'wide'), default='bench', help='current or former larger window')
    parser.add_argument('--old', type=Path, help='checkout of 506d407, the last release without the bounded list')
    options = parser.parse_args()
    counts = list(map(int, options.history.split(',')))
    chosen = list(filter(None, options.only.split(',')))
    result = dict(revision(ROOT), os=platform.system(), version=platform.release(), arch=platform.machine(), cpus=os.cpu_count(), limit=LIMIT)
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        binaries = build(root / 'new', chosen)
        with ThreadingHTTPServer(('127.0.0.1', 0), Fixture) as server:
            server.events, server.lock = [], threading.Lock()
            server.blocked, server.release, server.cancelled = (threading.Event() for _ in range(3))
            threading.Thread(target=server.serve_forever, daemon=True).start()
            runner = Runner(binaries['cli'], root, server)
            try:
                if options.old:
                    result['old'] = revision(options.old)
                    old = build(root / 'old', [], options.old.resolve(strict=True))
                    result['compatible'] = compatible(root, runner, binaries, old)
                    print('load-compatible', json.dumps(result['compatible'], ensure_ascii=False), flush=True)
                if 'guidance' in chosen:
                    result['guidance'] = guidance(root, runner, binaries)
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
    result['problems'] = judge(result)
    print('load-metrics ' + json.dumps(result, ensure_ascii=False, separators=(',', ':')), flush=True)
    require(not result['problems'], '; '.join(result['problems']))


if __name__ == '__main__':
    main()
