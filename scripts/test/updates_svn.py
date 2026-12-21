"""Three local commits, a read-only svnserve, independent exports and a selective Java replay."""

import argparse
from contextlib import contextmanager
from datetime import datetime, timedelta
from dataclasses import replace
from unittest.mock import patch
import json
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / 'tests/compiler'))

from compiler.lower import Rejected
from compiler.crawler import Crawlers
from compiler.review import intervention
from compiler.track import Snapshot, change_time, checkout, follow, head, official_index, poll, synchronize
from test_track import MAPPER, ORIGIN, approved, fixture, snapshot
from tracked import rehearsal
from tools.m0.mirror import files, tree_digest


@contextmanager
def serve(repo):
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        port = sock.getsockname()[1]
    with subprocess.Popen(
        [
            'svnserve',
            '-d',
            '--foreground',
            '--read-only',
            '--listen-host',
            '127.0.0.1',
            '--listen-port',
            str(port),
            '-r',
            repo,
        ]
    ) as proc:
        try:
            for _ in range(100):
                if proc.poll() is not None:
                    raise RuntimeError('svnserve exited')
                try:
                    with socket.create_connection(('127.0.0.1', port), timeout=1):
                        break
                except OSError:
                    time.sleep(0.05)
            else:
                raise RuntimeError('svnserve not ready')
            yield f'svn://127.0.0.1:{port}/fixture'
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(5)
                except subprocess.TimeoutExpired:
                    proc.kill()


def trial(root, lab, delivery=None):
    repo = root / 'repo'
    subprocess.run(['svnadmin', 'create', repo], check=True, timeout=20)
    url = repo.as_uri() + '/fixture'

    def svn(*args):
        return (
            subprocess.check_output(
                ['svn', '--non-interactive', '--no-auth-cache', '--config-dir', root / 'config', *args],
                timeout=30,
            )
            .decode()
            .strip()
        )

    def export(remote, revision, source):
        cache = root / f'cache-{revision}'
        first, second = [cache / tag / 'trunk' for tag in ['full', 'replica']]
        entries = files(source)
        pin = dict(url=remote, uuid=uuid, revision=revision, sha256=tree_digest(entries), files=len(entries))
        if head(pin) != revision:
            raise RuntimeError('unexpected SVN version')
        return Snapshot(first, second, pin)

    a, b = [fixture(root / str(i), i) for i in (1, 2)]
    svn('import', a, url, '-m', 'first')
    uuid = svn('info', '--show-item', 'repos-uuid', url)
    wc = root / 'writer'
    svn('checkout', url, wc)
    with serve(repo) as remote:
        old = export(remote, 1, a)
        svn('delete', wc / 'src')
        shutil.copytree(b / 'src', wc / 'src')
        svn('add', wc / 'src')
        svn('commit', wc, '-m', 'second')
        found = poll(old.pin)
        if found['current'] != 2 or not found['requires_review'] or found['pinned'] != 1:
            raise RuntimeError('update missed')
        for invalid in [dict(old.pin, revision=3), dict(old.pin, uuid='wrong')]:
            try:
                head(invalid)
            except Rejected:
                continue
            raise RuntimeError('mismatched revision accepted')
        new = export(remote, 2, b)
        # Exercise the controller with our isolated repository and the two real local exports.
        pins = root / 'approved.json'
        pins.write_text(json.dumps(dict(trunk=old.pin)), encoding='utf-8')

        def compare(first, second, *, regression=False):
            started = time.monotonic_ns()
            before, after = first.source.parents[1], second.source.parents[1]
            scratch = Path(tempfile.mkdtemp(dir=root))
            origin = delivery.origin if delivery else ORIGIN
            recipe = approved(scratch, second.pin['sha256'], 2, parent_version=second.pin['revision'], origin=origin)
            if regression:
                recipe = replace(recipe, cases={'negative': (origin + '/old/a', origin + '/bad')})
            recipes = {MAPPER: recipe}
            with patch('compiler.track.PINS', pins), patch('tools.m0.acquire.source', return_value=remote):
                if lab is not None:
                    result = follow(lab, before, after, first.pin, second.pin, lab / (uuid + '.git'), recipes)
                    if 'image' not in result['environment'] or not result['poll_started']:
                        raise RuntimeError('offline verification missing')
                    return result, None
                left, right = checkout(before, first.pin), checkout(after, second.pin)
                builder = Crawlers(scratch, recipes)
                report = synchronize(left, right, root / 'private.git', builder, changed_at=change_time(second.pin))
                report['comparison_ns'] = time.monotonic_ns() - started
                return report, builder

        def record(result):
            start, end = result['upstream_at'], result['finished_at']
            elapsed = datetime.fromisoformat(end) - datetime.fromisoformat(start)
            if elapsed // timedelta(milliseconds=1) != result['tracking_ms']:
                raise RuntimeError('inconsistent tracking latency')
            print(f'svn-clock upstream_at={start} finished_at={end}', flush=True)

        original = subprocess.check_output

        def interrupted(args, **kwargs):
            if 'checkout' in args:
                raise subprocess.TimeoutExpired(args, kwargs['timeout'])
            return original(args, **kwargs)

        with patch('tools.m0.acquire.subprocess.check_output', side_effect=interrupted):
            try:
                compare(old, new)
            except subprocess.TimeoutExpired:
                if old.source.parents[1].exists():
                    raise RuntimeError('incomplete cache committed')
            else:
                raise RuntimeError('interruption not propagated')
        report, _ = compare(old, new)
        record(report)
        ok = [k for k, v in report['results'].items() if v['status'] == 'tested']
        if (
            ok != [MAPPER]
            or not report['tracking_ms']
            or len(report['results']) != 4
            or report['retire'] != ['jd.plugins.decrypter.Removed']
            or len(report['mirrors']) != 2
        ):
            raise RuntimeError('tracking mismatch')
        print(
            'svn-replay revisions=2 affected_plugins=4 approved=1 held=3 retired=1 cases=4 elapsed_ms='
            + str(report['tracking_ms']),
            flush=True,
        )

        changed = fixture(root / '3', 2, 3)
        path = 'src/jd/plugins/Parent.java'
        shutil.copyfile(changed / path, wc / path)
        svn('commit', wc, '-m', 'parent only')
        latest = export(remote, 3, changed)
        update, _ = compare(new, latest)
        record(update)
        child = update['results'][MAPPER]
        if (
            update['modified'] != ['jd.plugins.Parent']
            or not update['tracking_ms']
            or update['changed_files'] != 1
            or set(update['results']) != {MAPPER, 'jd.plugins.decrypter.Sibling', 'jd.plugins.hoster.Pending'}
            or [k for k, v in update['results'].items() if v['status'] == 'tested'] != [MAPPER]
            or child['status'] != 'tested'
            or child['record']['source']['revision'] != 3
            or child['record']['probe'][1] != report['results'][MAPPER]['record']['probe'][1] + 'x'
            or any(child['record']['variants'][rt]['status'] != 'equal' for rt in ('dsl', 'wasm'))
        ):
            raise RuntimeError('inherited update missed')
        print(
            'svn-parent-only revision=3 affected_plugins=3 approved=1 held=2 cases=4 elapsed_ms='
            + str(update['tracking_ms'])
        )

        if delivery:
            for revision, event, manual in [(2, report, 3), (3, update, 2)]:
                if event['outcomes'] != {'tested': 1, 'manual_review': manual}:
                    raise RuntimeError('inconsistent per-revision counts')
                times = event['rebuild_ns']
                if times.keys() != event['outcomes'].keys() or min(times.values()) <= 0:
                    raise RuntimeError('missing rebuild duration')
                print(f'svn-outcome r{revision} tested=1 manual_review={manual} unmeasured=0 '
                      f'retired={len(event["retire"])} comparison_us={event["comparison_ns"] // 1000} '
                      f'tested_ns={times["tested"]} manual_review_ns={times["manual_review"]}')
            # No human decisions or waiting times are observed in a synthetic run.
            human = intervention({2: 'unknown', 3: 'unknown'})
            if human['unknown'] != 2 or human['rate'] is not None:
                raise RuntimeError('inferred a manual intervention rate')
            print('svn-intervention updates=2 unknown=2 rate=unmeasured wait=unmeasured')
            original = report['results'][MAPPER]
            if original['record']['source']['sha256'] != child['record']['source']['sha256']:
                raise RuntimeError('unexpected local child edit')
            rejected, _ = compare(new, latest, regression=True)
            if (rejected['outcomes'] != {'manual_review': 2, 'differential_failure': 1}
                    or rejected['tracking_ms'] is not None or 'payloads' in rejected['results'][MAPPER]):
                raise RuntimeError('regression promoted')
            print('svn-regression refused=1 manual_review=2 generated=0 tracking_ms=unmeasured '
                  f'failure_ns={rejected["rebuild_ns"]["differential_failure"]}')
            checks = []

            def run_once(previous):
                status = poll(previous.pin)
                if status['current'] != latest.pin['revision']:
                    raise RuntimeError('unapproved revision')
                if status['requires_review']:
                    repeat, builder = compare(previous, latest)
                    if repeat['results'] != update['results']:
                        raise RuntimeError('unstable approved comparison')
                    for runtime in ('dsl', 'wasm'):
                        checks.append(delivery.exercise(runtime, builder, original, repeat['results'][MAPPER]))
                return status

            run_once(new)
            result = run_once(latest)
            if (result['requires_review'] or result['pinned'] != 3 or len(checks) != 2
                    or delivery.signed != 8 or len(delivery.events) != 6):
                raise RuntimeError('unexpected delivery counts')
            for check_stage in checks:
                check_stage()
            print(f'svn-current revision=3 changes=0 new_signatures=0 retained=2 poll_us={result["poll_ns"]//1000}')
    try:
        poll(latest.pin)
    except subprocess.CalledProcessError:
        print('svn-unavailable current=unknown tracking_ms=unmeasured')
    else:
        raise RuntimeError('stopped repository reported as current')


def stale_reference(root, lab):
    source = fixture(root / 'stale', 2)
    (source / 'src/jd/plugins/Child.java').write_text(
        'package jd.plugins; public class Child { DownloadLink retired; }', encoding='utf-8'
    )
    try:
        official_index(lab, snapshot(root, 40, source))
    except Rejected as err:
        if err.reason == 'unresolved_dependency':
            print('svn-retired fixed class without source rejected')
            return
        raise
    raise RuntimeError('resolved a plugin class absent from the candidate tree')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--lab', type=Path, help='use the private pinned M0 analysis environment')
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory).resolve()
        lab = args.lab.resolve() if args.lab else None
        if lab is not None:
            trial(root, lab)
            stale_reference(root, lab)
        else:
            with rehearsal(root) as delivery:
                trial(root, lab, delivery)
