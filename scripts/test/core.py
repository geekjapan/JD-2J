"""Build and exercise the CGO-free user distribution. No JDK is needed here."""

import argparse
import os
from pathlib import Path
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--bench', action='store_true')
    options = parser.parse_args()
    os.chdir(ROOT)
    os.environ.update(CGO_ENABLED='0', GOWORK='off', PYTHONUTF8='1')
    subprocess.run(['go', 'version'], check=True)
    if subprocess.check_output(['gofmt', '-l', 'cmd', 'internal']):
        raise ValueError('run gofmt on the native source')
    for cmd in [
        ['go', 'mod', 'download'],
        ['go', 'mod', 'verify'],
        ['go', 'vet', '-mod=readonly', './...'],
        ['go', 'test', '-mod=readonly', '-timeout=3m', '-v', '-count=1', './...'],
    ]:
        subprocess.run(cmd, check=True)
    with tempfile.TemporaryDirectory() as tmp:
        binary = Path(tmp) / ('jd2j.exe' if os.name == 'nt' else 'jd2j')
        subprocess.run(
            ['go', 'build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-o', str(binary), './cmd/jd2j'],
            check=True,
        )
        subprocess.run(
            [sys.executable, 'scripts/test/native.py', str(binary)] + (['--bench'] if options.bench else []),
            check=True,
        )
    subprocess.run(['git', 'diff', '--exit-code', '--', 'go.mod', 'go.sum'], check=True)


if __name__ == '__main__':
    main()
