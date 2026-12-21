"""Rehearse a local set of three real archives. No credentials, tags or upload client."""

import argparse
from hashlib import file_digest
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
from zipfile import ZipFile

from releases import CANDIDATE, ROOT, approve_test_set, draft, require, sign, verify_records
from tools.distribution import build_reports, check_build, check_set


def rehearse(source, work, reports, assembly_only):
    os.chdir(ROOT)
    if (source.is_symlink() or source.resolve().is_relative_to(ROOT)
            or subprocess.check_output(['git', 'status', '--porcelain'])):
        raise ValueError('use a clean checkout and an external input directory')
    head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
    matrix = json.loads((ROOT / 'tools/candidate-inputs.json').read_bytes())
    expected = {f'jd2j-{osname}-{row["arch"]}.zip': (osname, row['arch']) for osname, row in matrix.items()}
    require(set(matrix) == {'darwin', 'linux', 'windows'}, 'missing target')
    names = set(expected) | {name + '.sha256' for name in expected}
    require({f.name for f in source.iterdir()} == names, 'expected three ZIPs and three checksums')
    folder = work / 'copies'
    folder.mkdir(mode=0o700)
    for name in names:
        path = source / name
        if path.is_symlink() or not path.is_file() or path.stat().st_size > (650 << 20 if name in expected else 128):
            raise ValueError('invalid candidate asset')
        shutil.copyfile(path, folder / name)
    receipts, hashes = [], {}
    for name, (target, arch) in expected.items():
        archive = folder / name
        with archive.open('rb') as stream:
            digest = file_digest(stream, 'sha256').hexdigest()
        receipt = folder / (name + '.sha256')
        require(receipt.read_bytes() == f'{digest}  {name}\n'.encode(), 'wrong checksum')
        check_build(reports[target], name, digest, CANDIDATE, head)
        if not assembly_only:
            require(reports[target]['host_tested'], 'host test required')
        with ZipFile(archive) as z:
            verify_records(z, head, target, arch)
        receipts.append(receipt)
        hashes[name] = digest

    verifier = work / 'pluginctl'
    subprocess.run(['go', 'build', '-trimpath', '-mod=readonly', '-o', verifier, './cmd/pluginctl'],
                   env=dict(os.environ, CGO_ENABLED='0'), check=True, timeout=240)
    public = sign(receipts)
    reviewer, signed = approve_test_set(folder, CANDIDATE, head, public)
    anchors = dict(verifier=verifier, public=public, reviewer=reviewer, reports=reports)
    assets = check_set(folder, signed, CANDIDATE, head, **anchors)
    require(len(assets) == 9, 'incomplete set')
    try:
        draft(folder, signed, CANDIDATE, head, **anchors)
    except ValueError as e:
        require(str(e) == 'internal build', 'unexpected publication decision')
    else:
        raise RuntimeError('internal candidate allowed for publication')

    def refused():
        try:
            check_set(folder, signed, CANDIDATE, head, **anchors)
        except ValueError:
            return
        raise RuntimeError('changed set accepted')

    archive = folder / next(iter(expected))
    with archive.open('r+b') as edited:
        original = edited.read(1)
        edited.seek(0)
        edited.write(bytes([original[0] ^ 1]))
        edited.flush()
        refused()
        edited.seek(0)
        edited.write(original)

    first, second = receipts[:2]
    stamp = folder / (first.name + '.sig')
    stamp.rename(work / 'held')
    refused()
    (work / 'held').rename(stamp)
    first.write_bytes(second.read_bytes())
    refused()
    hosts = sorted(k for k, v in reports.items() if v['host_tested'])
    print('offline-set ' + json.dumps(dict(head=head, hashes=hashes, assets=9, verified=3, host_tested=hosts, missing='denied',
                                          mixed='denied', tampered='denied', publication='denied', uploaded=0), sort_keys=True))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('source', type=Path)
    parser.add_argument('--reports', type=Path, required=True)
    parser.add_argument('--assembly-only', action='store_true', help='allow cross-build records for internal tests only')
    args = parser.parse_args()
    os.environ.update(GOWORK='off', GOPROXY='off', GOTOOLCHAIN='local')
    with tempfile.TemporaryDirectory() as tmp:
        rehearse(args.source.absolute(), Path(tmp), build_reports(args.reports), args.assembly_only)
