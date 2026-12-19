import tempfile
import unittest
from pathlib import Path

from tools.m0.mirror import files
from tools.m0.release_gate import verify
from tools.m0.rights import signals


class RightsTests(unittest.TestCase):
    def test_markers_are_not_grants(self):
        sample = '// "AppWork Utilities" License\npackage t;\n// GNU Lesser General Public License\n'
        self.assertEqual(signals(sample)[0], ['LGPL', 'LicenseRef-AppWork-Utilities'])
        self.assertEqual(signals('String m = "copyright claim: Artistic License 2.0";'), ([], []))

    def test_unapproved_or_changed_artifacts(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            p = root / 'artifact'
            p.write_bytes(b'fixture')
            with self.assertRaises(ValueError):
                verify(root, {})
            approved = {
                'artifact': dict(
                    sha256=files(root)['artifact'], decision='ALLOW', license='MIT', review_commit='1' * 40
                )
            }
            verify(root, approved)
            p.write_bytes(b'different')
            with self.assertRaises(ValueError):
                verify(root, approved)
            (root / 'other.jar').touch()
            with self.assertRaises(ValueError):
                verify(root, approved)
