"""Exercise kernel controls only inside the dedicated, small offline probe container."""

import errno
import json
import os
import signal
import subprocess
import sys
import time
from pathlib import Path

CG = Path('/sys/fs/cgroup')


def counter(name, key):
    return int(dict(line.split() for line in (CG / name).read_text().splitlines())[key])


def verify(stress):
    interfaces = [device for device in Path('/sys/class/net').iterdir() if (device / 'flags').is_file()]
    quota, period = map(int, (CG / 'cpu.max').read_text().split())
    if (
        not Path('/.dockerenv').is_file()
        or os.geteuid() == 0
        or int((CG / 'memory.max').read_text()) != (128 << 20 if stress else 2 << 30)
        or int((CG / 'memory.swap.max').read_text()) != 0
        or int((CG / 'pids.max').read_text()) != (20 if stress else 128)
        or quota * 4 != (1 if stress else 8) * period
        or not os.statvfs('/adapter').f_flag & os.ST_RDONLY
        or not any(p.name == 'lo' for p in interfaces)
        or any(int((p / 'flags').read_text(), 16) & 1 for p in interfaces if p.name != 'lo')
    ):
        raise RuntimeError('probe isolation unavailable')


def exercise():
    verify(True)
    before = counter('cpu.stat', 'nr_throttled')
    until = time.monotonic() + 0.8
    while time.monotonic() < until:
        pass
    throttled = counter('cpu.stat', 'nr_throttled') - before
    before = counter('memory.events', 'oom_kill')
    result = subprocess.run([sys.executable, '-I', '-c', 'bytearray(160 << 20)'], timeout=15)
    denied = counter('memory.events', 'oom_kill') - before
    if throttled < 1 or result.returncode != -signal.SIGKILL or denied < 1:
        raise RuntimeError('kernel did not enforce required limits')
    children = []
    try:
        for _ in range(20):
            try:
                children.append(subprocess.Popen(['/bin/sleep', '10']))
            except OSError as exc:
                if exc.errno != errno.EAGAIN or not children:
                    raise
                break
        else:
            raise RuntimeError('PID limit ineffective')
    finally:
        for child in children:
            child.kill()
            child.wait(timeout=2)
    print(json.dumps(dict(throttled=throttled, memory_denials=denied, children_reaped=len(children))))


if __name__ == '__main__':
    if sys.argv[1:] == ['stress']:
        exercise()
    else:
        verify(False)
