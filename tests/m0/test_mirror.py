import subprocess
import tempfile
import unittest
from pathlib import Path

from tools.m0.mirror import mirror


class MirrorTests(unittest.TestCase):
    def test_replay_drift_and_restore(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            a, b, repo = root / 'export', root / 'second', root / 'mirror.git'
            for p in (a, b):
                p.mkdir()
                (p / 'first').write_bytes(b'hello')
                (p / 'keep file').write_bytes(b'v1')
            args = (a, b, repo, 'svn://example.org/root', '12345678-1234-1234-1234-123456789abc')
            first = mirror(*args, 10)
            self.assertEqual(first, mirror(*args, 10))
            (a / 'first').unlink()
            with self.assertRaisesRegex(ValueError, 'replica differs'):
                mirror(*args, 11)
            (b / 'first').unlink()
            for p in (a, b):
                (p / 'keep file').write_bytes(b'v2')
                (p / 'new').write_bytes(b'added')
            with self.assertRaisesRegex(ValueError, 'refusing'):
                mirror(*args, 10)
            with self.assertRaisesRegex(ValueError, 'digest'):
                mirror(*args, 11, first['sha256'])
            second = mirror(*args, 11)
            git = ['git', '--git-dir', str(repo)]
            changes = subprocess.check_output(git + ['diff', '--name-status', first['ref'], second['ref']])
            self.assertEqual(changes.splitlines(), [b'D\tfirst', b'M\tkeep file', b'A\tnew'])
            self.assertEqual(subprocess.check_output(git + ['show', first['ref'] + ':first']), b'hello')
            other = mirror(*args[:4], '22345678-1234-1234-1234-123456789abc', 10)
            self.assertNotEqual(first['ref'], other['ref'])
