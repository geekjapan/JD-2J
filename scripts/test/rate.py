"""Compare aggregate byte and job limits with an unpaced loopback origin, through the CLI and the daemon.

Throughput covers the whole command or request, including startup, durable writes and final verification.
A limited run must use at least nine tenths of its limit, and no second may exceed it by more than one block per job.
Every condition is reported before one of these fails the test.

The origin measures that second, as the bytes that left its small send buffer. The recorded progress of the daemon is
reported beside it but not judged: a block counts when it is durable, so a write that is late at the start of the second
and prompt at its end moves bytes into it that were read before.
"""

import argparse
from bisect import bisect_left
from http.server import ThreadingHTTPServer
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import threading
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from interface import channel, wait_for_cleanup
from load import Remote, revision
from native import BLOCK, DIGEST, MIB, Origin, Runner, TOTAL, require
from tools.distribution import ROOT

SUFFIX = '.exe' if os.name == 'nt' else ''


class Body:
    """Log the bytes of each finished write, and end the request before the last one.

    The client may ask for its next block as soon as it has the last bytes, before this thread runs again.
    """

    def __init__(self, target, server, length):
        self.target, self.server, self.left = target, server, length

    def write(self, data):
        self.left -= len(data)
        if self.left == 0:
            self.finish()
        size = self.target.write(data)
        with self.server.lock:
            self.server.sent.append((time.perf_counter(), len(data)))
        return size

    def finish(self):
        self.left = -1
        with self.server.lock:
            self.server.active -= 1

    def __getattr__(self, name):
        return getattr(self.target, name)


class Bulk(Origin):
    def setup(self):
        # Whatever waits in a buffer has not been read by the client.
        self.request.setsockopt(socket.SOL_SOCKET, socket.SO_SNDBUF, len(BLOCK))
        super().setup()

    def do_GET(self):
        server = self.server
        with server.lock:
            server.active += 1
            server.most = max(server.most, server.active)
        self.path, self.body = '/bulk', None
        try:
            super().do_GET()
        finally:
            if self.body is None:
                with server.lock:
                    server.active -= 1
            elif self.body.left >= 0:
                self.body.finish()

    def send_header(self, keyword, value):
        if keyword == 'Content-Length':
            self.length = int(value)
        super().send_header(keyword, value)

    def end_headers(self):
        super().end_headers()
        self.wfile = self.body = Body(self.wfile, self.server, self.length)


def fastest(points):
    """Highest rate over at least one second between samples of a growing total."""
    times, best = [t for t, _ in points], 0
    for i, (start, before) in enumerate(points):
        for j in range(bisect_left(times, start + 1), min(bisect_left(times, start + 1.1), len(points))):
            best = max(best, (points[j][1] - before) / (times[j] - start))
    return best / MIB


def through_daemon(daemon_path, runner, folder, names, options):
    with channel([daemon_path, '-dir', folder, '-fixture-origin', runner.origin, *options], folder, runner.env) as daemon:
        remote = Remote(daemon.line(), daemon)
        start, seen = time.perf_counter(), []
        for name in names:
            remote.add(runner.origin, name, size=TOTAL, sha256=DIGEST)
        while True:
            jobs = remote.jobs().values()
            now = time.perf_counter() - start
            seen.append((now, sum(j['received'] for j in jobs)))
            require(all(j['state'] != 'failed' for j in jobs) and now < 60, 'daemon transfer')
            if all(j['state'] == 'complete' for j in jobs):
                break
            time.sleep(0.05)
        daemon.send('stop')
        require(daemon.proc.wait(timeout=30) == 0, 'daemon exit')
    return now, fastest(seen)


def through_cli(command, folder, env):
    """A wait with a timeout polls every 50 ms on POSIX, so a timer enforces the limit instead."""
    start = time.perf_counter()
    with subprocess.Popen(command, env=env, cwd=folder, stdout=subprocess.DEVNULL) as proc:
        timer = threading.Timer(120, proc.kill)
        timer.start()
        try:
            code = proc.wait()
            seconds = time.perf_counter() - start
        finally:
            timer.cancel()
    require(code == 0, 'CLI transfer')
    return seconds


def cumulative(sent):
    total, points = 0, []
    for at, size in sorted(sent):
        points.append((at, total))
        total += size
    return points


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--trials', type=int, default=5)
    options = parser.parse_args()
    print('rate-source', json.dumps(revision(ROOT)), flush=True)
    with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(('127.0.0.1', 0), Bulk) as server:
        root = Path(tmp)
        files = {name: root / (name + SUFFIX) for name in ('jd2j', 'daemon')}
        for name, path in files.items():
            subprocess.run(['go', 'build', '-trimpath', '-mod=readonly', '-buildvcs=false', '-o', path, './cmd/' + name],
                           check=True, cwd=ROOT, env=dict(os.environ, GOWORK='off', CGO_ENABLED='0'))
        server.events, server.lock, server.active, server.most, server.sent = [], threading.Lock(), 0, 0, []
        server.release, server.blocked, server.cancelled = (threading.Event() for _ in range(3))
        threading.Thread(target=server.serve_forever, daemon=True).start()
        runner, failed = Runner(files['jd2j'], root, server), []
        try:
            for trial in range(options.trials):
                for client, rate, jobs, count in (
                    ('cli', 0, 1, 1), ('cli', 16, 1, 1), ('cli', 16, 4, 4), ('cli', 32, 2, 4), ('daemon', 0, 2, 4), ('daemon', 32, 2, 4),
                ):
                    folder = root / f'{client}-{rate}-{jobs}-{trial}'
                    folder.mkdir(mode=0o700)
                    names = [f'bulk-{i}.bin' for i in range(count)]
                    limits = ['-rate', str(rate * MIB), '-jobs', str(jobs), '-connections', '4']
                    server.most, server.sent, recorded = 0, [], None
                    if client == 'cli':
                        for name in names:
                            runner.add(folder, name)
                        seconds = through_cli(runner.cmd(folder, 'run', *limits), folder, runner.env)
                    else:
                        seconds, recorded = through_daemon(files['daemon'], runner, folder, names, limits)
                    wait_for_cleanup(folder)
                    for name in names:
                        runner.check(folder, name)
                    average = count * TOTAL / MIB / seconds
                    window = fastest(cumulative(server.sent))
                    print('rate-sample', trial + 1, json.dumps(dict(
                        client=client, limit=rate, jobs=jobs, files=count, seconds=round(seconds, 2), average=round(average, 1),
                        used=round(average / rate, 2) if rate else None, fastest_second=round(window, 1) if window else None,
                        fastest_recorded=round(recorded, 1) if recorded else None, requests=server.most,
                    )), flush=True)
                    case = f'{client}-{rate}-{jobs} trial {trial + 1}'
                    if server.most > jobs:
                        failed.append(f'{case} sent {server.most} requests at once')
                    if rate and average > rate:
                        failed.append(f'{case} averaged {average:.1f}')
                    if average < 0.9 * rate:
                        failed.append(f'{case} used only {average:.1f}')
                    if rate and window > rate + jobs:
                        failed.append(f'{case} reached {window:.1f} in one second')
        finally:
            server.shutdown()
        require(not failed, 'rate limit: ' + ', '.join(failed))


if __name__ == '__main__':
    main()
