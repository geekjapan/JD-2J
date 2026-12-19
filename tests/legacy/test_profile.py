import os
import socket
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from tools.legacy import sandbox


class Profile(unittest.TestCase):
    def test_no_remote_endpoint(self):
        with patch.dict(os.environ, {'DOCKER_HOST': 'tcp://example.invalid:1234'}):
            with self.assertRaises(RuntimeError):
                sandbox.arguments(Path.cwd(), 'jd2j-legacy-' + 'a' * 26)

    def test_legacy_profile(self):
        name = 'jd2j-legacy-' + 'a' * 26
        if os.name != 'posix':
            with self.assertRaises(RuntimeError):
                sandbox.arguments(Path.cwd(), name)
            return
        with (
            tempfile.TemporaryDirectory() as tmp,
            patch.dict(os.environ, {'DOCKER_HOST': ''}),
            patch.object(sandbox.subprocess, 'check_output') as context,
            patch.object(os, 'geteuid', return_value=1000),
            socket.socket(socket.AF_UNIX) as endpoint,
        ):
            base = Path(tmp).resolve()
            base.chmod(0o700)
            context.return_value = 'tcp://example.invalid:1234'
            with self.assertRaises(RuntimeError):
                sandbox.arguments(base, name)
            sock = base / 'd'
            endpoint.bind(str(sock))
            context.return_value = f'unix://{sock}'
            pin = base / 'jdk.iid'
            pin.write_text('unverified')
            with self.assertRaises(ValueError):
                sandbox.arguments(base, name)
            pin.write_text(sandbox.IMAGE)
            with self.assertRaises(ValueError):
                sandbox.arguments(base, name)
            with patch.object(sandbox, 'check_runtime', return_value=base / 'runtime') as checked:
                args = sandbox.arguments(base, name)
                checked.assert_called_once_with(base, sandbox.RUNTIME)
            for flag in (
                '--network=none',
                '--read-only',
                '--rm',
                '--pull=never',
                '--cap-drop=ALL',
                '--security-opt=no-new-privileges',
                '--pids-limit=128',
                '--memory=2g',
                '--memory-swap=2g',
                '--cpus=2',
                '--log-driver=none',
            ):
                self.assertIn(flag, args)
            mounts = [arg for arg in args if arg.startswith('type=bind,')]
            self.assertEqual(len(mounts), 3)
            self.assertIn('org.jd2j.session=' + name, args)
            self.assertTrue(all(arg.endswith(',readonly') for arg in mounts))
            base.chmod(0o755)
            with self.assertRaises(ValueError):
                sandbox.arguments(base, name)
