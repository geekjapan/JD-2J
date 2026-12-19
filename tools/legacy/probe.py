"""Check offline kernel limits before launching the compatibility lab."""

import secrets
import subprocess
import sys
from pathlib import Path

from tools.legacy.sandbox import arguments


def main(cache):
    name = 'jd2j-legacy-' + secrets.token_hex(13)
    args = arguments(cache, name, stress=True)
    args[2] = 'run'
    subprocess.run(['docker', *args], stdin=subprocess.DEVNULL, check=True, timeout=135)
    ids = subprocess.check_output(['docker', *args[:2], 'ps', '-aq', '--filter', f'name=^/{name}$'], text=True)
    if ids.strip():
        raise RuntimeError('probe container remained after termination')


if __name__ == '__main__':
    main(Path(sys.argv[1]))
