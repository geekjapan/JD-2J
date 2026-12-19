import tempfile
import unittest
from pathlib import Path

from tools.m0.mirror import files
from tools.m0.release_gate import verify
from tools.m0.rights import review, signals


class RightsTests(unittest.TestCase):
    def test_missing_review_evidence(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / 'sample.txt').write_bytes(b'synthetic CI rejection control')
            row = dict(sha256=files(root)['sample.txt'], decision='ALLOW', license='MIT')
            with self.assertRaisesRegex(ValueError, 'missing review evidence'):
                verify(root, {'sample.txt': row})

    def test_markers_are_not_grants(self):
        sample = '// "AppWork Utilities" License\npackage t;\n// GNU Lesser General Public License\n'
        self.assertEqual(signals(sample)[0], ['LGPL', 'LicenseRef-AppWork-Utilities'])
        self.assertEqual(signals('String m = "copyright claim: Artistic License 2.0";'), ([], []))

    def test_rights_scope_never_follows_a_filename_alone(self):
        item = dict(
            project='trunk',
            revision=54386,
            path='src/jd/plugins/hoster/HightailCom.java',
            markers=['GPL-3.0-or-later'],
        )
        sample = review(item)
        self.assertIn('correctDownloadLink', sample['translation'])
        self.assertIn('corresponding-source-and-build', sample['source_review'])
        self.assertEqual(review(dict(item, project='other'))['translation'], 'HOLD')
        self.assertEqual(review(dict(item, revision=1))['compatibility'], 'HOLD')
        with self.assertRaisesRegex(ValueError, 'sample terms'):
            review(dict(item, markers=[]))
        archive = review(dict(project='trunk', revision=54386, path='other.jar', members=[]))
        self.assertEqual(archive['rules'], ['NOASSERTION'])
        self.assertIn('check-each-archive-member', archive['pending'])
        self.assertIn('find-applicable-grant', archive['pending'])
        self.assertEqual(archive['compatibility'], 'HOLD')
        mixed = review(dict(item, path='mixed.java', markers=['LGPL', 'LicenseRef-AppWork-Utilities']))
        self.assertIn('separate-mixed-terms', mixed['pending'])
        self.assertIn('determine-commercial-and-service-use', mixed['pending'])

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
