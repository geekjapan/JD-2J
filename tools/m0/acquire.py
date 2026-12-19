"""Acquire pinned SVN exports for local inspection. Never build or publish them here."""

import argparse
import datetime
import json
import subprocess
import tempfile
import xml.etree.ElementTree as ET
from pathlib import Path

from tools.m0.mirror import files, tree_digest, versions

PINS = Path(__file__).resolve().parents[2] / 'upstream/manifests/snapshots.json'


def source(name):
    if name == 'utils':
        return 'svn://svn.appwork.org/utils'
    return 'svn://svn.jdownloader.org/jdownloader/' + name


def acquire(dest, pins):
    dest = dest.resolve()
    if dest.is_relative_to(PINS.parents[2]):
        raise ValueError('place upstream sources outside this checkout')
    if dest.exists():
        raise FileExistsError(dest)
    with tempfile.TemporaryDirectory(dir=dest.parent) as tmp:
        staging = Path(tmp) / 'checkout'
        collect(staging, pins)
        staging.rename(dest)


def collect(dest, pins):
    dest.mkdir(mode=0o700)
    (dest / 'lists').mkdir()
    for name, pin in pins.items():
        url, rev = pin['url'], str(pin['revision'])
        if name not in ('trunk', 'browser', 'MyJDownloaderClient', 'utils') or not rev.isdecimal():
            raise ValueError('unexpected project or revision')
        if url != source(name):
            raise ValueError('unexpected source')
        target = url + '@' + rev

        def svn(*args, cwd=None):
            return subprocess.check_output(
                ['svn', '--config-dir', dest / 'client', '--non-interactive', '--no-auth-cache', *args],
                timeout=900,
                cwd=cwd,
            )

        info = svn('info', '--xml', '-r', rev, target)
        if ET.fromstring(info).findtext('entry/repository/uuid') != pin['uuid']:
            raise ValueError('unexpected repository UUID')
        (dest / f'{name}.xml').write_bytes(info)
        listing = svn('list', '-R', '--xml', '-r', rev, target)
        (dest / 'lists' / f'{name}.xml').write_bytes(listing)
        wc = dest / 'checkouts' / name
        for directory in ('full', 'checkouts', 'replica'):
            (dest / directory).mkdir(exist_ok=True)
        export = ('export', '-q', '--ignore-externals', '--ignore-keywords', '-r')
        svn(*export, rev, target, dest / 'full' / name)
        svn('checkout', '-q', '--ignore-externals', '-r', rev, target, wc)
        (dest / 'lists' / f'{name}-wc.xml').write_bytes(svn('info', '--xml', '-R', '.', cwd=wc))
        externals = svn('propget', '--xml', '-R', 'svn:externals', wc)
        (dest / 'lists' / f'{name}-local-externals.xml').write_bytes(externals)
        svn(*export, 'BASE', wc, dest / 'replica' / name)
        manifest = files(dest / 'full' / name)
        if (
            manifest != files(dest / 'replica' / name)
            or len(manifest) != pin['files']
            or tree_digest(manifest) != pin['sha256']
            or manifest.keys() != versions(dest, name, pin).keys()
        ):
            raise ValueError(f'{name}: input verification failed')
        print(datetime.datetime.now(datetime.UTC).isoformat(), target, flush=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('new_directory', type=Path)
    args = parser.parse_args()
    acquire(args.new_directory.resolve(), json.loads(PINS.read_text()))
