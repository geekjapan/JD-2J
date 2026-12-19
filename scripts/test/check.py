import os
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
GO = ROOT / 'tools/m0/stack'


def main():
    os.chdir(ROOT)
    os.environ.update(CGO_ENABLED='0', GOWORK='off', PYTHONUTF8='1')
    for call in (
        ['java', '-version'],
        ['go', 'version'],
        [sys.executable, '--version'],
        [sys.executable, '-m', 'compileall', '-q', 'tools', 'tests', 'scripts', 'compiler'],
        [sys.executable, '-m', 'unittest', 'discover', '-s', 'tests/m0', '-v'],
        [sys.executable, '-m', 'unittest', 'discover', '-s', 'tests/legacy', '-v'],
        [sys.executable, '-m', 'unittest', 'discover', '-s', 'tests/compiler', '-v'],
        [sys.executable, 'scripts/test/legacy.py'],
    ):
        subprocess.run(call, check=True)
    if subprocess.check_output(['gofmt', '-l', '.'], cwd=GO):
        raise ValueError('run gofmt in tools/m0/stack')
    for call in (
        ['mod', 'download'],
        ['mod', 'verify'],
        ['vet', '-mod=readonly', './...'],
        ['test', '-mod=readonly', '-v', '-count=1', '-timeout=30s', './...'],
    ):
        subprocess.run(['go', *call], cwd=GO, check=True)
    subprocess.run(
        ['git', 'diff', '--exit-code', '--', 'tools/m0/stack/go.mod', 'tools/m0/stack/go.sum'], check=True
    )


if __name__ == '__main__':
    main()
