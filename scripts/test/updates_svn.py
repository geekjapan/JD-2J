"""Two local commits, a read-only svnserve, independent exports and a selective Java replay."""

from contextlib import contextmanager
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
from compiler.track import Snapshot, fixture_indices, follow, head
from test_track import MAPPER, approved, fixture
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


def trial(root):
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
        first, second, wc = [root / f'{tag}-{revision}' for tag in ['export', 'replica', 'wc']]
        rev = str(revision)
        entries = files(source)
        pin = dict(url=remote, uuid=uuid, revision=revision, sha256=tree_digest(entries), files=len(entries))
        if head(pin) != revision:
            raise RuntimeError('unexpected SVN version')
        svn('export', '--ignore-externals', '--ignore-keywords', '-r', rev, remote + '@' + rev, first)
        svn('checkout', '--ignore-externals', '-r', rev, remote + '@' + rev, wc)
        svn('export', '--ignore-externals', '--ignore-keywords', '-r', 'BASE', wc, second)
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
        start = time.monotonic_ns()
        if head(old.pin) != 2:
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
        recipes = {MAPPER: approved(root, new.pin['sha256'], 2)}
        lab = root / 'lab'
        lab.mkdir(mode=0o700)
        with (
            patch('compiler.track.PINS', pins),
            patch('compiler.track.checkout', side_effect=[old, new]) as checkout,
            patch('compiler.track.official_index', side_effect=fixture_indices(old, new)) as lab_index,
        ):
            report = follow(lab, a, b, old.pin, new.pin, lab / 'private.git', recipes)
            if checkout.call_count != 2 or lab_index.call_count != 2 or not report['poll_started']:
                raise RuntimeError('missing reviewed snapshot')
        ok = [k for k, v in report['results'].items() if v['status'] == 'tested']
        if (
            ok != [MAPPER]
            or len(report['results']) != 4
            or report['retire'] != ['jd.plugins.decrypter.Removed']
            or len(report['mirrors']) != 2
        ):
            raise RuntimeError('tracking mismatch')
        print(
            'svn-replay revisions=2 affected_plugins=4 approved=1 held=3 retired=1 cases=4 elapsed_ms='
            + str((time.monotonic_ns() - start) // 1000000)
        )


if __name__ == '__main__':
    with tempfile.TemporaryDirectory() as directory:
        trial(Path(directory))
