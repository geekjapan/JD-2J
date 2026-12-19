"""Verify the exact contents of an unpacked release against reviewed file digests."""

import argparse
import json
import re
from pathlib import Path

from tools.m0.mirror import files


def verify(directory, approvals):
    content = files(directory)
    if content.keys() != approvals.keys():
        raise ValueError('package and reviewed inventory differ')
    for name, digest in content.items():
        row = approvals[name]
        if row.get('sha256') != digest or row.get('decision') != 'ALLOW':
            raise ValueError('unapproved package content')
        if (
            not re.fullmatch(r'[0-9a-f]{40}', row.get('review_commit', ''))
            or not isinstance(row.get('license'), str)
            or row['license'].strip() in ('', 'NOASSERTION', 'NONE')
        ):
            raise ValueError('missing review evidence')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory', type=Path)
    args = parser.parse_args()
    manifest = Path(__file__).resolve().parents[2] / 'upstream/manifests/redistribution.json'
    verify(args.directory, json.loads(manifest.read_text()))
