"""Prepare pinned notice dependencies explicitly, then assemble them offline."""

import argparse
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess

from tools.release_inputs import build_environment

ROOT = Path(__file__).resolve().parents[1]
APACHE = 'cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30'
CACHE = Path(os.environ.get('JD2J_NOTICES', Path.home() / '.cache/jd2j/notices'))


def catalogue():
    return json.loads((ROOT / 'tools/candidate-notices.json').read_bytes())


def checked(data, expected):
    if not data.strip() or sha256(data).hexdigest() != expected:
        raise ValueError('notice changed, review required')
    return data


def fetch(row):
    destination = CACHE / row['sha256']
    if destination.exists():
        checked(destination.read_bytes(), row['sha256'])
        return
    data = subprocess.check_output([
        'curl', '--disable', '--fail', '--silent', '--show-error', '--proto', '=https',
        '--retry', '2', '--max-time', '40', '--max-filesize', '262144', row['url'],
    ], timeout=140)
    checked(data, row['sha256'])
    with destination.open('xb') as output:
        output.write(data)


def texts(reviewed, target):
    """Include complete upstream notice files, then explicitly pinned embedded attributions."""
    paths = json.loads(subprocess.check_output(['go', 'env', '-json', 'GOMODCACHE', 'GOROOT'],
                                                env=build_environment(), timeout=15))
    cache = Path(paths['GOMODCACHE'])
    roots = {'Go': Path(paths['GOROOT'])}
    parts = {}
    for (name, version), row in sorted(reviewed.items()):
        root = cache / f'{name}@{version}'
        if name == 'github.com/wailsapp/wails/v3':
            roots['Wails'] = root
        for file, digest in sorted(row['files'].items()):
            parts[f'{name}@{version}/{file}'] = checked((root / file).read_bytes(), digest)
    for label, row in catalogue().items():
        if 'targets' in row and target not in row['targets']:
            continue
        if 'url' in row:
            source = CACHE / row['sha256']
        else:
            group, file = label.split('/', 1)
            source = roots[group] / file
        data = checked(source.read_bytes(), row['sha256'])
        if 'lines' in row:
            start, end = row['lines']
            lines = data.splitlines(keepends=True)
            if not 1 <= start <= end <= len(lines):
                raise ValueError('invalid notice range')
            data = b''.join(lines[start - 1:end])
        parts[label] = data
    contents = b''.join(b'\n===== ' + name.encode() + b' =====\n\n' + body + b'\n' for name, body in parts.items())
    return {
        'LICENSE.txt': checked((ROOT / 'LICENSE').read_bytes(), APACHE),
        'THIRD-PARTY.txt': contents,
    }, {k: sha256(v).hexdigest() for k, v in parts.items()}


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--prepare', action='store_true', required=True)
    parser.parse_args()
    if CACHE.resolve().is_relative_to(ROOT):
        raise ValueError('use an external notice cache')
    CACHE.mkdir(mode=0o700, parents=True, exist_ok=True)
    entries = [row for row in catalogue().values() if 'url' in row]
    with ThreadPoolExecutor(max_workers=4) as pool:
        list(pool.map(fetch, entries))
    print('Verified', len(entries), 'external notices')
