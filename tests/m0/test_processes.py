import subprocess
import sys
import unittest
from unittest.mock import patch

from scripts.test import native


class ProcessMeasurement(unittest.TestCase):
    def test_windows_reused_parent_id(self):
        # Return children first, as Win32_Process makes no ordering guarantee.
        with (
            patch.object(native.sys, 'platform', 'win32'),
            patch.object(native.subprocess, 'check_output') as read,
            patch('builtins.print'),
        ):
            root = b'40 8 8192 100 worker.exe\n'
            stale = b'44 40 4096 99 older process.exe\n'
            read.return_value = stale + root
            self.assertEqual(native.memory(40), 8192)
            self.assertIsNone(native.windows_processes()[44][0])
            for created in (0, 100, 101):
                child = f'48 40 2048 {created} WebView.exe\n'.encode()
                read.return_value = stale + child + root
                self.assertEqual(native.windows_processes()[48], (40, 2048, 'webview.exe'))
                with self.assertRaisesRegex(RuntimeError, 'child process'):
                    native.memory(40)
            read.return_value = root.replace(b' 100 ', b' 0 ')
            with self.assertRaisesRegex(RuntimeError, 'creation time'):
                native.memory(40)
            read.return_value = b'44 40 0 101 helper.exe\n' + root
            self.assertEqual(native.windows_processes()[44], (40, 0, 'helper.exe'))
            with self.assertRaisesRegex(RuntimeError, 'child process'):
                native.memory(40)
            read.return_value = root.replace(b' 8192 ', b' 0 ')
            with self.assertRaisesRegex(RuntimeError, 'measure RSS'):
                native.memory(40)
            read.return_value = root + root
            with self.assertRaisesRegex(RuntimeError, 'duplicate'):
                native.memory(40)

    def test_live_child_is_detected(self):
        # The sampler launches ps or PowerShell, so its own PID cannot be the subject.
        script = """
import subprocess, sys
print('ready')
if sys.stdin.readline():
    with subprocess.Popen([sys.executable, '-c', 'import sys; sys.stdin.read()'], stdin=subprocess.PIPE) as child:
        print(child.pid)
        sys.stdin.read()
"""
        with subprocess.Popen(
            [sys.executable, '-u', '-c', script], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True
        ) as worker:
            try:
                self.assertEqual(worker.stdout.readline().strip(), 'ready')
                self.assertGreater(native.memory(worker.pid), 0)
                worker.stdin.write('start\n')
                worker.stdin.flush()
                child = int(worker.stdout.readline())
                if sys.platform == 'win32':
                    self.assertEqual(native.windows_processes(worker.pid)[child][0], worker.pid)
                with self.assertRaisesRegex(RuntimeError, 'child process'):
                    native.memory(worker.pid)
            finally:
                worker.communicate(timeout=10)
        self.assertEqual(worker.returncode, 0)
