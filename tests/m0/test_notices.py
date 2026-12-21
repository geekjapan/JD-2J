from hashlib import sha256
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from tools import distribution as dist, notices


class Notices(unittest.TestCase):
    def test_notice_inputs(self):
        self.assertEqual(sha256((dist.ROOT / 'LICENSE').read_bytes()).hexdigest(), notices.APACHE)
        with tempfile.TemporaryDirectory() as tmp, patch.object(notices, 'CACHE', Path(tmp)):
            row = dict(url='https://fixture.invalid/notice', sha256=sha256(b'expected').hexdigest())
            with patch.object(notices.subprocess, 'check_output', return_value=b'changed'):
                with self.assertRaises(ValueError):
                    notices.fetch(row)
            self.assertFalse(list(Path(tmp).iterdir()))
            with patch.object(notices.subprocess, 'check_output', return_value=b'expected'):
                notices.fetch(row)
            (Path(tmp) / row['sha256']).write_bytes(b'changed')
            with self.assertRaises(ValueError):
                notices.fetch(row)

    def test_reject_unreviewed_build_inputs(self):
        module = {('test', 'v1'): 'digest'}
        graph = dict(programs={'cli': ['example']}, packages={'example': dict(origin='test@v1')},
                     modules={'test': 'v1'})

        def digest(data):
            return sha256(dist.encoded(data)).hexdigest()

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / 'tools').mkdir()
            pin = dict(arch='amd64', sha256=digest(graph), retained=digest({'data': ['jd2j']}))
            (root / 'tools/candidate-inputs.json').write_bytes(dist.encoded({'linux': pin}))
            with (
                patch.object(dist, 'ROOT', root),
                patch.object(dist, 'candidate_dependencies', return_value={}),
                patch.object(dist, 'source_inventory', return_value=(graph, {'data': b'content'})),
                patch.object(notices, 'texts', return_value=({}, {})),
            ):
                def audit(arch='amd64', binary=b'content', deps=frozenset(['test@v1'])):
                    return dist.materials('go', module, 'linux', arch, {'jd2j': binary}, {'cli': deps})

                self.assertIn('inventory.json', audit()[0])
                for change in [dict(arch='arm64'), dict(binary=b'changed'), dict(deps=set())]:
                    with self.assertRaises(ValueError):
                        audit(**change)
                graph['extra'] = True
                with self.assertRaises(ValueError):
                    audit()

    def test_canonical_members(self):
        docs = {name: b'record' for name in dist.RECORDS}
        data = docs | {Path(p).name: b'program' for p in dist.PROGRAMS.values()}
        with tempfile.TemporaryDirectory() as tmp, patch.object(dist, 'inspect_binaries', return_value=(data, 'amd64')):
            archive = Path(tmp) / 'fixture.zip'

            def check():
                with ZipFile(archive) as z:
                    dist.verify_records(z, 'unused', 'linux', 'amd64')

            dist.write_zip(archive, data)
            check()
            with archive.open('ab') as output:
                output.write(b'unlisted')
            with self.assertRaisesRegex(ValueError, 'noncanonical'):
                check()
            for changed in [data | {'NOTICE.txt': b'other'}, data | {'extra': b'file'},
                            {k: v for k, v in data.items() if k != 'LICENSE.txt'}]:
                dist.write_zip(archive, changed, mode='w')
                with self.assertRaises(ValueError):
                    check()
