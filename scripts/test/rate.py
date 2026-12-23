"""Compare aggregate byte and job limits with an unpaced loopback origin, through the CLI and the daemon.

Throughput covers the whole command or request, including startup, durable writes and final verification.
A limited run must use at least nine tenths of its limit, and no second may exceed it by more than one block per job.
Every condition is reported before one of these fails the test.
"""

import argparse
from http.server import ThreadingHTTPServer
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from interface import channel, wait_for_cleanup
from load import Remote, revision
from native import DIGEST, MIB, Origin, Runner, TOTAL, require
from tools.distribution import ROOT

SUFFIX = '.exe' if os.name == 'nt' else ''


class Bulk(Origin):
    def do_GET(self):
        server = self.server
        with server.lock:
            server.active += 1
            server.most = max(server.most, server.active)
        self.path = '/bulk'
        try:
            super().do_GET()
        finally:
            with server.lock:
                server.active -= 1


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
    # Progress advances in 1 MiB blocks, so a one second window can overstate the rate by one block per job.
    window = max((b - a) / (t - s) for i, (s, a) in enumerate(seen) for t, b in seen[i + 1:] if t - s >= 1) if seen[-1][0] - seen[0][0] >= 1 else None
    return now, window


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
        server.events, server.lock, server.active, server.most = [], threading.Lock(), 0, 0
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
                    server.most, window = 0, None
                    if client == 'cli':
                        for name in names:
                            runner.add(folder, name)
                        start = time.perf_counter()
                        subprocess.run(runner.cmd(folder, 'run', *limits), check=True, timeout=120, env=runner.env, cwd=folder, stdout=subprocess.DEVNULL)
                        seconds = time.perf_counter() - start
                    else:
                        seconds, window = through_daemon(files['daemon'], runner, folder, names, limits)
                    wait_for_cleanup(folder)
                    for name in names:
                        runner.check(folder, name)
                    average = count * TOTAL / MIB / seconds
                    require(server.most <= jobs and (rate == 0 or average <= rate), 'limit exceeded')
                    print('rate-sample', trial + 1, json.dumps(dict(
                        client=client, limit=rate, jobs=jobs, files=count, seconds=round(seconds, 2), average=round(average, 1),
                        used=round(average / rate, 2) if rate else None, fastest_second=round(window / MIB, 1) if window else None,
                        requests=server.most,
                    )), flush=True)
                    if average < 0.9 * rate:
                        failed.append(f'{client}-{rate}-{jobs} trial {trial + 1} used only {average:.1f}')
                    if rate and window and window > (rate + jobs) * MIB:
                        failed.append(f'{client}-{rate}-{jobs} trial {trial + 1} reached {window / MIB:.1f} in one second')
        finally:
            server.shutdown()
        require(not failed, 'rate limit: ' + ', '.join(failed))


if __name__ == '__main__':
    main()
