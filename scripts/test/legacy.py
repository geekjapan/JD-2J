"""Test trusted probes only. Never load JDownloader or user settings on the host."""

import os
import shutil
import signal
import socket
import subprocess
import sys


def limited(kind):
    import resource

    if kind == 'cpu':
        import time

        resource.setrlimit(resource.RLIMIT_CPU, (1, 2))
        deadline = time.process_time() + 4
        while time.process_time() < deadline:
            sum(i * i for i in range(30000))
        return 'ineffective'
    import mmap

    try:
        resource.setrlimit(resource.RLIMIT_AS, (96 << 20, 96 << 20))
    except (ValueError, OSError):
        return 'unsupported'
    try:
        with mmap.mmap(-1, 160 << 20):
            return 'ineffective'
    except OSError:
        return 'denied'


def connection():
    if sys.platform == 'darwin' and shutil.which('sandbox-exec'):
        prefix = ['sandbox-exec', '-p', '(version 1)(allow default)(deny network*)']
    elif sys.platform == 'linux' and shutil.which('unshare'):
        prefix = ['unshare', '--user', '--map-root-user', '--net']
    else:
        return 'no-profile'
    with socket.socket() as origin:
        origin.bind(('127.0.0.1', 0))
        origin.listen(1)
        args = [sys.executable, '-I', __file__, 'connect', str(origin.getsockname()[1])]
        if subprocess.check_output(args, timeout=5).strip() != b'reachable':
            raise RuntimeError('loopback control failed')
        trial = subprocess.run([*prefix, *args], timeout=5, capture_output=True)
        if trial.returncode:
            return 'profile-unavailable'
        value = trial.stdout.strip().decode()
        if value not in ('blocked', 'reachable'):
            raise RuntimeError('invalid probe')
        return value


def main():
    if os.name == 'posix':
        prefix = [sys.executable, '-I', __file__]
        cpu = subprocess.run([*prefix, 'cpu'], timeout=20)
        mem = subprocess.check_output([*prefix, 'memory'], timeout=8).strip().decode()
        if cpu.returncode not in (-signal.SIGXCPU, -signal.SIGKILL):
            raise RuntimeError('no CPU limit')
        if mem not in ('unsupported', 'ineffective', 'denied') or sys.platform == 'linux' and mem != 'denied':
            raise RuntimeError('unexpected memory result')
        print(f'legacy-limits os={sys.platform} cpu=stopped memory={mem} network={connection()}', flush=True)
    subprocess.run(
        [
            'go',
            'test',
            '-mod=readonly',
            '-v',
            '-count=1',
            '-timeout=2m',
            '-tags=legacy_probe',
            './runtime/legacy',
        ],
        check=True,
    )


if __name__ == '__main__':
    if len(sys.argv) == 1:
        main()
    elif sys.argv[1] == 'connect':
        with socket.socket() as client:
            client.settimeout(1)
            try:
                client.connect(('127.0.0.1', int(sys.argv[2])))
            except OSError:
                print('blocked')
            else:
                print('reachable')
    else:
        print(limited(sys.argv[1]))
