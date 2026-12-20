from hashlib import sha256
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from tools import distribution as dist


class Candidate(unittest.TestCase):
    def test_macos_target(self):
        with patch.object(dist, 'PLATFORM', 'darwin'), patch.object(dist.subprocess, 'check_output') as read:
            env = dist.gui_environment()
            for setting in ('CGO_CFLAGS', 'CGO_LDFLAGS'):
                self.assertIn('-mmacosx-version-min=12.0', env[setting])
            command = '  cmd LC_BUILD_VERSION\n  cmdsize 32\n platform MACOS\n    minos 12.0\n      sdk 27.2\n'
            read.return_value = command
            dist.verify_macos_target('desktop')
            for report in (
                '',
                command.replace('MACOS', 'IOS'),
                command.replace('12.0', '11.0'),
                command + command,
                command.replace('minos', 'cmd LC_BUILD_VERSION\nminos'),
            ):
                read.return_value = report
                with self.assertRaisesRegex(ValueError, 'macOS'):
                    dist.verify_macos_target('desktop')

    def test_reject_changed_module_before_build(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp).resolve()
            desktop = root / 'frontend/desktop'
            desktop.mkdir(parents=True)
            proxy = root / 'proxy'
            cache = root / 'cache'
            version = 'v1.0.0'
            name = 'example.org/fixture'
            index = proxy / name / '@v'
            index.mkdir(parents=True)
            module = f'module {name}\n\ngo 1.23\n'
            (index / (version + '.mod')).write_bytes(module.encode())
            (index / (version + '.info')).write_bytes(b'{"Version":"v1.0.0","Time":"2024-01-01T00:00:00Z"}')
            with ZipFile(index / (version + '.zip'), 'w') as archive:
                archive.writestr(f'{name}@{version}/go.mod', module)
                archive.writestr(f'{name}@{version}/fixture.go', b'package fixture\n')
            (root / 'go.mod').write_bytes(b'module example.org/core\n\ngo 1.23\n')
            (desktop / 'go.mod').write_bytes(
                f'module example.org/ui\n\ngo 1.23\nrequire {name} {version}\n'.encode()
            )
            with (
                patch.object(dist, 'ROOT', root),
                patch.dict(
                    os.environ,
                    GOPROXY=proxy.as_uri(),
                    GOMODCACHE=str(cache),
                    GOSUMDB='off',
                    GONOPROXY='none',
                    GOTOOLCHAIN='local',
                ),
            ):
                dist.verify_modules()
                source = cache / f'{name}@{version}/fixture.go'
                source.chmod(0o600)
                source.write_bytes(b'package fixture\nconst Changed = true\n')
                with self.assertRaises(subprocess.CalledProcessError) as failure:
                    dist.build(root)
                self.assertEqual(failure.exception.cmd, ['go', 'mod', 'verify'])

    def test_reviewed_modules_and_notices(self):
        with (
            tempfile.TemporaryDirectory() as temp,
            patch.object(dist.subprocess, 'check_output', return_value=temp),
        ):
            root = Path(temp)
            with patch.object(dist, 'ROOT', root):
                (root / 'frontend/desktop').mkdir(parents=True)
                (root / 'frontend/desktop/go.sum').touch()
                (root / 'tools').mkdir()
                module = root / 'example.org/mod@v1.0.0'
                module.mkdir(parents=True)
                notice = module / 'LICENSE'
                notice.write_bytes(b'test')
                row = dict(
                    version='v1.0.0',
                    primary='MIT',
                    targets=['linux'],
                    files={'LICENSE': sha256(notice.read_bytes()).hexdigest()},
                )
                (root / 'tools/candidate-dependencies.json').write_bytes(
                    dist.encoded({'example.org/mod': row})
                )
                (root / 'go.sum').write_bytes(b'example.org/mod v1.0.0 h1:test\n')
                key = 'example.org/mod', 'v1.0.0'
                modules = {key: 'h1:test'}

                def audit(pins):
                    return dist.candidate_dependencies('go1.26.12', pins, 'linux')

                self.assertEqual(audit(modules), {key: row})
                for bad in [{}, {key: 'h1:other'}, modules | {('example.org/other', 'v2'): 'test'}]:
                    with self.assertRaises(ValueError):
                        audit(bad)
                with self.assertRaises(ValueError):
                    dist.candidate_dependencies('go1.26.12', modules, 'darwin')
                notice.write_bytes(b'changed')
                with self.assertRaisesRegex(ValueError, 'notice'):
                    audit(modules)
