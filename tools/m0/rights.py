"""Create a local evidence ledger, without copying license texts or inferring permissions."""

import argparse
import collections
import hashlib
import json
import os
import re
import zipfile
from pathlib import Path

from tools.m0.mirror import files, tree_digest, versions

SIGNALS = {
    'LicenseRef-AppWork-Utilities': r'"AppWork Utilities" License',
    'LicenseRef-MyJDownloaderClient': r'"My JDownloader Client" License',
    'GPL-3.0-or-later': r'GNU General Public License.{0,160}version 3.{0,90}any later version',
    'LGPL': r'GNU (?:Lesser|Library) General Public License|\bLGPL\b',
    'Artistic-2.0': r'Artistic License 2\.0',
    'Apache-2.0': r'Apache License,? Version 2\.0|apache.org/licenses/LICENSE-2.0',
    'BSD-style': r'redistribution and use in source and binary forms',
    'MIT-style': r'Permission is hereby granted, free of charge',
    'Beerware': r'beer-ware license',
    'MPL': r'Mozilla Public License',
}
NATIVE = re.compile(r'\.(?:exe|dll|so(?:\.\d+)*|dylib|jnilib)$|(?:^|/)(?:ffmpeg|ffprobe)$', re.I)
SAMPLES = {
    'src/jd/plugins/hoster/HightailCom.java': ['correctDownloadLink', 'requestFileInformation'],
    'src/jd/plugins/decrypter/PinterestComShorturl.java': ['createNewBrowserInstance', 'decryptIt'],
    'src/jd/plugins/hoster/AmazonCloud.java': ['getPage'],
    'src/jd/plugins/hoster/DirectHTTP.java': [],
}
SOURCE_REVIEW = {
    'GPL-3.0-or-later': 'corresponding-source-and-build',
    'LGPL': 'version-library-source-and-relink',
    'Artistic-2.0': 'modified-version-options',
    'LicenseRef-AppWork-Utilities': 'commercial-terms-or-agpl-network-scope',
    'LicenseRef-MyJDownloaderClient': 'commercial-terms-or-agpl-network-scope',
    'MPL': 'covered-file-scope',
}


def signals(text):
    comments = re.findall(r'^\s*(?://+|/\*+|\*)[ \t]?(.*)$', text, re.M)
    normalized = ' '.join(' '.join(comments).split())
    markers = sorted(k for k, v in SIGNALS.items() if re.search(v, normalized, re.I))
    copyrights = [
        i
        for i, line in enumerate(text.splitlines(), 1)
        if re.match(r'\s*(?://+|/\*+|\*)\s*copyright\b', line, re.I)
    ]
    return markers, copyrights


def review(row):
    path = row['path']
    markers = row.get('markers', [])
    rules = markers or ['NOASSERTION']
    questions = ['distribution-scope-and-compatibility']
    if not row.get('claims'):
        questions.append('identify-rightsholder')
    if not markers:
        questions.append('find-applicable-grant')
    elif len(markers) > 1:
        questions.append('separate-mixed-terms')
    if any(key.startswith('LicenseRef-') for key in markers):
        questions.append('determine-commercial-and-service-use')
    if 'members' in row:
        questions.append('check-each-archive-member')
    if NATIVE.search(path):
        questions.append('identify-native-build-and-sources')
    if Path(path).suffix.lower() in {'.png', '.jpg', '.jpeg', '.gif', '.ico', '.svg', '.psd', '.icons8'}:
        questions.append('artwork-and-trademark-permission')
    if row.get('related'):
        questions.append('verify-related-notice-scope')
    sample = row['project'] == 'trunk' and row['revision'] == 54386 and path in SAMPLES
    if sample and markers != ['GPL-3.0-or-later']:
        raise ValueError('sample terms changed')
    return dict(
        basis='docs/LICENSE_POLICY.md#ledger',
        rules=rules,
        notice='verify-attribution-license-and-modifications' if markers else 'unresolved-do-not-omit',
        source_review=sorted({SOURCE_REVIEW.get(key, 'inspect-exact-grant') for key in rules}),
        pending=questions,
        inspection='pinned-local-only',
        compatibility='isolated-sample' if sample else 'HOLD',
        translation=SAMPLES[path] if sample and SAMPLES[path] else 'HOLD',
    )


def audit(cache, output):
    pins = json.loads((Path(__file__).resolve().parents[2] / 'upstream/manifests/snapshots.json').read_text())
    counts = collections.Counter()
    by_project = {}
    licenses = collections.Counter()
    uses = collections.Counter()
    for name, pin in sorted(pins.items()):
        directory = cache / 'full' / name
        hashes = files(directory)
        digest = tree_digest(hashes)
        if digest != pin['sha256']:
            raise ValueError(f'{name}: unpinned input')
        revisions = versions(cache, name, pin)
        by_project[name] = len(hashes)
        for relative, digest in hashes.items():
            f = directory / relative
            row = dict(
                project=name,
                path=relative,
                sha256=digest,
                last_change=revisions[relative],
                revision=pin['revision'],
                uuid=pin['uuid'],
                redistribution='HOLD',
            )
            counts['files'] += 1
            if f.suffix.lower() == '.java':
                text = f.read_text(encoding='utf-8', errors='replace')
                markers, copyright_lines = signals(text)
                lines = text.splitlines()
                row['claims'] = [
                    re.sub(r'\S+@\S+', '[redacted]', lines[i - 1].strip()[:256]) for i in copyright_lines
                ]
                row.update(markers=markers, copyright_lines=copyright_lines)
                licenses[' + '.join(markers) or 'NOASSERTION'] += 1
                counts['java'] += 1
            if NATIVE.search(relative):
                counts['native_files'] += 1
            if f.suffix.lower() in ('.jar', '.zip'):
                counts[f.suffix[1:].lower()] += 1
                row['members'] = []
                with zipfile.ZipFile(f) as archive:
                    members = archive.infolist()
                    if len(members) > 100000 or sum(m.file_size for m in members) > 512 * 1024**2:
                        raise ValueError('archive review limit exceeded')
                    for m in members:
                        if m.is_dir():
                            continue
                        with archive.open(m) as stream:
                            member = hashlib.file_digest(stream, 'sha256').hexdigest()
                        row['members'].append([m.filename, member])
                        counts['archive_files'] += 1
                        if NATIVE.search(m.filename):
                            counts['native_members'] += 1
                        if re.search(r'(^|/)(license|copying|notice)(\.|$)', m.filename, re.I):
                            row.setdefault('notices', []).append(m.filename)
            row['related'] = sorted(
                {
                    p + ext
                    for p in (relative, Path(relative).with_suffix('').as_posix())
                    for ext in ('.license', '.info', '.dep.json')
                    if p + ext in hashes
                }
            )
            row['review'] = review(row)
            uses['other_files'] += row['review']['compatibility'] == 'HOLD'
            uses['isolated_samples'] += row['review']['compatibility'] == 'isolated-sample'
            uses['translation_samples'] += row['review']['translation'] != 'HOLD'
            uses['pending_review'] += bool(row['review']['pending'])
            output.write(json.dumps(row, sort_keys=True) + '\n')
    return dict(
        counts=counts, projects=by_project, java_markers=licenses, local_scope=uses, redistribution='HOLD'
    )


def new_ledger(cache, target):
    if (
        os.name != 'posix'
        or cache.is_relative_to(Path(__file__).resolve().parents[2])
        or target.resolve().parent != cache
        or cache.stat().st_mode & 0o077
    ):
        raise ValueError('ledger must be in the private cache outside this checkout')
    return open(target, 'x', encoding='utf-8', opener=lambda path, flags: os.open(path, flags, 0o600))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('cache', type=Path)
    parser.add_argument('private_ledger', type=Path)
    a = parser.parse_args()
    with new_ledger(a.cache.resolve(), a.private_ledger) as out:
        print(json.dumps(audit(a.cache.resolve(), out), sort_keys=True, indent=2))
