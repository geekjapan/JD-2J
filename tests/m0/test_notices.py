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
            native = dict(static={'native': {'crt.o': 'a' * 64}}, imports={})
            pin = dict(arch='amd64', sha256=digest(graph), retained=digest({'data': ['jd2j']}),
                       native=[digest(native)], runtime_notices=['runtime'])
            (root / 'tools/candidate-inputs.json').write_bytes(dist.encoded({'linux': pin}))
            with (
                patch.object(dist, 'ROOT', root),
                patch.object(dist, 'candidate_dependencies', return_value={}),
                patch.object(dist, 'source_inventory', return_value=(graph, {'data': b'content'})),
                patch.object(notices, 'texts', return_value=({}, {'runtime': 'checked'})),
            ):
                def audit(arch='amd64', binary=b'content', deps=frozenset(['test@v1']), profile=native):
                    return dist.materials('go', module, 'linux', arch, {'jd2j': binary}, {'cli': deps}, profile)

                self.assertIn('inventory.json', audit()[0])
                with patch.object(notices, 'texts', return_value=({}, {})):
                    with self.assertRaisesRegex(ValueError, 'missing notices'):
                        audit()
                for change in [dict(arch='arm64'), dict(binary=b'changed'), dict(deps=set()), dict(profile={})]:
                    with self.assertRaises(ValueError):
                        audit(**change)
                graph['extra'] = True
                with self.assertRaises(ValueError):
                    audit()

    def test_release_checkout(self):
        head = '1' * 40
        with patch.object(dist.subprocess, 'check_output') as command:
            command.side_effect = [b'', head, head]
            self.assertEqual(dist.checkout('v1.0.3'), head)
            self.assertEqual(command.call_args.args[0][-1], 'refs/tags/v1.0.3^{commit}')
            for responses, tag in (([b'changed'], None), ([b'', head], dist.CANDIDATE),
                                   ([b'', head, '2' * 40], 'v1.0.3')):
                command.side_effect = responses
                with self.assertRaises(ValueError):
                    dist.checkout(tag)

    def test_build_reports(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for target in ('windows', 'linux', 'darwin'):
                with self.assertRaises(ValueError):
                    dist.build_reports(root)
                (root / (target + '.json')).write_bytes(dist.encoded({'target': target}))
            self.assertEqual(dist.build_reports(root)['linux']['target'], 'linux')
            (root / 'extra').touch()
            with self.assertRaises(ValueError):
                dist.build_reports(root)

    def test_linker_inputs(self):
        for setting in ('CC', 'CGO_LDFLAGS', 'PKG_CONFIG_PATH', 'GOFLAGS', 'LIBRARY_PATH', 'SDKROOT', 'DEVELOPER_DIR'):
            with patch.dict('os.environ', {setting: 'unreviewed'}), self.assertRaisesRegex(ValueError, setting):
                dist.release_inputs.build_environment()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lib = root / 'libsample.a'
            lib.write_bytes(b'runtime')
            trace = f'. {lib}\nhost link: test\n{root}/go-link-1/000002.o\n{lib}(part.o)\n{root}/libc.so.6\n{lib}\n'
            report = dist.release_inputs.link_inputs(trace, root)
            relative = trace.replace('. ' + str(lib), '. ' + lib.name)
            self.assertEqual(report, dist.release_inputs.link_inputs(relative, root))
            self.assertEqual(report, dist.release_inputs.link_inputs(trace.replace('\n', '\r\n'), root))
            self.assertEqual(report['objects'], {lib.name: sha256(b'runtime').hexdigest()})
            lib.write_bytes(b'updated')
            self.assertNotEqual(report['headers'], dist.release_inputs.link_inputs(trace, root)['headers'])
            for changed in ('', trace + str(root / 'extra.o'), trace + str(root / 'script.ld')):
                with self.assertRaises(ValueError):
                    dist.release_inputs.link_inputs(changed, root)

    def test_canonical_members(self):
        docs = {name: b'record' for name in dist.RECORDS}
        docs['inventory.json'] = dist.encoded({'native': {'static': {}}})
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
