"""Resolve one verified, local, offline sidecar environment for the Go lab driver."""

import json
import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT))
from tools.m0.run_lab import IMAGE, LAB, RUNTIME, check_runtime  # noqa: E402


def arguments(cache, name, stress=False):
    if os.name != 'posix' or os.geteuid() == 0 or os.environ.get('DOCKER_HOST'):
        raise RuntimeError('requires a non-root user and local Docker')
    if not re.fullmatch(r'jd2j-legacy-[a-z0-9]{26}', name):
        raise ValueError('invalid session')
    endpoint = subprocess.check_output(
        ['docker', 'context', 'inspect', '--format', '{{.Endpoints.docker.Host}}'], text=True
    ).strip()
    if not endpoint.startswith('unix:///') or not Path(endpoint[7:]).is_socket():
        raise RuntimeError('local Unix socket required')
    if cache.resolve() != cache or cache.is_relative_to(ROOT) or cache.stat().st_mode & 0o077:
        raise ValueError('use a private cache outside the checkout')
    if (cache / 'jdk.iid').read_text().strip() != IMAGE:
        raise ValueError('unverified image')
    mounts = {'/lab': LAB, '/adapter': ROOT / 'bridge/jdownloader'}
    if not stress:
        mounts['/build'] = check_runtime(cache, RUNTIME)
    memory = '128m' if stress else '2g'
    args = [
        '--host',
        endpoint,
        'create',
        '--rm',
        '-i',
        '--init',
        '--name',
        name,
        '--label',
        'org.jd2j.session=' + name,
        '--pull=never',
        '--network=none',
        '--read-only',
        '--cap-drop=ALL',
        '--security-opt=no-new-privileges',
        '--user',
        f'{os.getuid()}:{os.getgid()}',
        '--log-driver=none',
        '--pids-limit=' + ('20' if stress else '128'),
        '--memory=' + memory,
        '--memory-swap=' + memory,
        '--cpus=' + ('0.25' if stress else '2'),
        '--tmpfs',
        '/tmp:rw,noexec,nosuid,nodev,size=32m,mode=1777',
        '--tmpfs',
        '/work:rw,noexec,nosuid,nodev,size=384m,mode=1777',
        '-e',
        'HOME=/work/home',
        '--entrypoint=/usr/bin/timeout',
    ]
    for dest, source in mounts.items():
        if source.resolve() != source or any(c in str(source) for c in ',\n\r"'):
            raise ValueError('unsafe mount')
        args.extend(['--mount', f'type=bind,src={source},dst={dest},readonly'])
    return [*args, IMAGE, '-k', '2', '120', 'sh', '/adapter/probe.sh' if stress else '/adapter/launch.sh']


if __name__ == '__main__':
    print(json.dumps(arguments(Path(sys.argv[1]), sys.argv[2])))
