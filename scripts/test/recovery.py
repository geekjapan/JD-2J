"""Restore an older release and its private queue after a newer release has migrated a copy.

OLD is a checkout of the previous schema (for example 9acc353), given as a path. Synthetic loopback data only.
"""

import argparse
from hashlib import sha256
from http.server import ThreadingHTTPServer
import json
import os
from pathlib import Path
import platform
import shutil
import sqlite3
from statistics import median
import subprocess
import sys
import tempfile
import threading
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from native import MIB, Origin, Runner, TOTAL, require
from tools.distribution import ROOT

SUFFIX = '.exe' if os.name == 'nt' else ''


class Slow(Origin):
    def do_GET(self):
        # Later ranges wait until released, so the worker can be stopped or killed with a partial file.
        start = int(self.headers.get('Range', 'bytes=0-').split('=')[1].split('-')[0])
        if start >= 8 * MIB and not self.server.release.is_set():
            self.server.blocked.set()
            self.server.release.wait(60)
        try:
            super().do_GET()
        except ConnectionError:
            pass  # The killed or paused worker closes its connection on purpose.


def build(source, target):
    env = dict(os.environ, GOWORK='off', CGO_ENABLED='0')
    subprocess.run(['go', 'build', '-trimpath', '-mod=readonly', '-buildvcs=false', '-o', target, './cmd/jd2j'],
                   check=True, cwd=source, env=env)
    return target


def tree(folder):
    return {str(p.relative_to(folder)): sha256(p.read_bytes()).hexdigest() for p in sorted(folder.rglob('*')) if p.is_file()}


def schema(folder):
    db = sqlite3.connect((folder / '.jd2j/queue.db').as_uri() + '?mode=ro', uri=True)
    try:
        return db.execute('PRAGMA user_version').fetchone()[0]
    finally:
        db.close()


def states(runner, folder):
    return {j['name']: (j['state'], j['received']) for j in runner.call(folder, 'list')}


def interrupted(runner, folder, name, *, kill):
    server = runner.server
    server.blocked.clear()
    server.release.clear()
    job = runner.add(folder, name)
    proc = runner.spawn(folder, job['id'])
    try:
        require(server.blocked.wait(30), 'no partial transfer')
        if kill:
            proc.kill()
        else:
            runner.call(folder, 'pause', job['id'])
        proc.wait(30)
    finally:
        server.release.set()
        if proc.poll() is None:
            proc.kill()
        proc.communicate(timeout=30)
    return runner.call(folder, 'status', job['id'])


def finish(runner, folder):
    runner.server.events.clear()
    for name, (state, _) in states(runner, folder).items():
        if state == 'paused':
            job = next(j for j in runner.call(folder, 'list') if j['name'] == name)
            runner.call(folder, 'resume', job['id'])
    runner.call(folder, 'run')
    final = states(runner, folder)
    require(all(s == ('complete', TOTAL) for s in final.values()), f'unfinished jobs {final}')
    for name in final:
        runner.check(folder, name)
    return {path[1:]: min(s for p, s, *_ in runner.server.events if p == path) for path, *_ in runner.server.events}


def trial(root, old, new):
    live = root / 'live'
    live.mkdir(mode=0o700)
    old.server.release.set()
    done = old.add(live, 'done.bin')
    old.call(live, 'run', done['id'])
    paused = interrupted(old, live, 'paused.bin', kill=False)
    killed = interrupted(old, live, 'killed.bin', kill=True)
    old.add(live, 'queued.bin')
    require(paused['state'] == 'paused' and killed['state'] == 'running', 'unexpected interrupted states')
    require(min(paused['received'], killed['received']) >= MIB, 'no durable partial data')
    before = states(old, live)
    version = schema(live)

    start = time.perf_counter()
    backup = root / 'backup'
    shutil.copytree(live, backup)
    saved_ms = 1000 * (time.perf_counter() - start)
    original = tree(backup)
    require(original == tree(live), 'backup differs')

    start = time.perf_counter()
    require(states(new, live) == before, 'migration changed the queue')
    migrate_ms = 1000 * (time.perf_counter() - start)
    require(schema(live) > version, 'new release did not migrate')
    migrated = tree(live)
    refused = subprocess.run(old.cmd(live, 'list'), env=old.env, cwd=live, capture_output=True, timeout=30)
    require(refused.returncode == 1 and b'invalid job state' in refused.stderr and tree(live) == migrated, 'old release opened or changed the migrated queue')
    new_offsets = finish(new, live)

    start = time.perf_counter()
    restored = root / 'restored'
    shutil.copytree(backup, restored)
    require(states(old, restored) == before, 'restored queue differs')
    restore_ms = 1000 * (time.perf_counter() - start)
    require(schema(restored) == version, 'restored schema changed')
    old_offsets = finish(old, restored)
    total_ms = 1000 * (time.perf_counter() - start)
    require(tree(backup) == original, 'backup changed')
    expected = {'paused.bin': paused['received'], 'killed.bin': killed['received'], 'queued.bin': 0}
    require(new_offsets == expected and old_offsets == expected, f'resume offsets {new_offsets} {old_offsets} {expected}')
    return dict(
        bytes=sum(p.stat().st_size for p in backup.rglob('*') if p.is_file()), schema=[version, schema(live)],
        backup_ms=round(saved_ms, 1), migrate_ms=round(migrate_ms, 1), restore_ms=round(restore_ms, 1),
        recovered_ms=round(total_ms, 1), resumed_from=expected,
        refusal=refused.stderr.decode(errors='replace').strip(),
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('old', type=Path)
    parser.add_argument('--trials', type=int, default=5)
    options = parser.parse_args()
    with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(('127.0.0.1', 0), Slow) as server:
        root = Path(tmp)
        binaries = [build(options.old.resolve(strict=True), root / ('old' + SUFFIX)), build(ROOT, root / ('new' + SUFFIX))]
        server.events, server.lock = [], threading.Lock()
        server.blocked, server.release, server.cancelled = (threading.Event() for _ in range(3))
        threading.Thread(target=server.serve_forever, daemon=True).start()
        rows = []
        try:
            for i in range(options.trials):
                work = root / f'trial-{i}'
                work.mkdir()
                old, new = (Runner(b, work / side, server) if (work / side).mkdir() is None else None
                            for b, side in zip(binaries, ('old', 'new')))
                rows.append(trial(work, old, new))
                print('recovery-sample', i + 1, json.dumps(rows[-1]), flush=True)
        finally:
            server.release.set()
            server.shutdown()
    timings = {k: [r[k] for r in rows] for k in ('backup_ms', 'migrate_ms', 'restore_ms', 'recovered_ms')}
    print('recovery-metrics ' + json.dumps(dict(
        os=platform.system(), version=platform.release(), arch=platform.machine(), trials=len(rows),
        summary={k: dict(median=median(v), low=min(v), high=max(v)) for k, v in timings.items()},
    )), flush=True)


if __name__ == '__main__':
    main()
