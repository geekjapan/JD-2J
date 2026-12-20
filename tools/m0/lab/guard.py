"""Fail before starting any untrusted code unless the offline Linux lab is active."""

import json
import os
import socket
import sys
from pathlib import Path


def verify():
    if sys.platform != 'linux' or not Path('/.dockerenv').is_file() or os.geteuid() == 0:
        raise RuntimeError('requires a non-root Linux lab')
    status = dict(row.split(':', 1) for row in Path('/proc/self/status').read_text().splitlines())
    if any(int(status[key], 16) for key in ('CapEff', 'CapPrm', 'CapBnd')):
        raise RuntimeError('unexpected capabilities')
    if int(status['NoNewPrivs']) != 1 or int(status['Seccomp']) != 2:
        raise RuntimeError('missing kernel restrictions')
    if Path('/var/run/docker.sock').exists() or Path('/Users').exists():
        raise RuntimeError('unexpected host files')
    if not os.statvfs('/').f_flag & os.ST_RDONLY:
        raise RuntimeError('writable root filesystem')
    for directory in ('/inputs', '/lab', '/build', '/analysis', '/study.json'):
        if Path(directory).exists() and not os.statvfs(directory).f_flag & os.ST_RDONLY:
            raise RuntimeError('untrusted input must be read-only')
    if len(Path('/proc/net/route').read_text().splitlines()) > 1:
        raise RuntimeError('external network route')
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        try:
            sock.connect(('192.0.2.1', 9))
        except OSError as err:
            if err.errno != 101:
                raise
        else:
            raise RuntimeError('network reachable')
    cg = Path('/sys/fs/cgroup')
    memory = int((cg / 'memory.max').read_text())
    pids = int((cg / 'pids.max').read_text())
    quota, period = map(int, (cg / 'cpu.max').read_text().split())
    if not (0 < memory <= 5 * 1024**3 and 0 < pids <= 512 and 0 < quota <= 4 * period):
        raise RuntimeError('missing resource limits')
    return dict(
        uid=os.geteuid(),
        memory=memory,
        pids=pids,
        cpus=quota / period,
        root='read-only',
        network='no-route',
        capabilities=0,
        seccomp=2,
    )


if __name__ == '__main__':
    print(json.dumps(verify(), sort_keys=True), flush=True)
