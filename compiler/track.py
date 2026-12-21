"""Compare reviewed SVN exports. Polling discovers revisions but cannot approve them."""

import argparse
from collections import defaultdict
from collections import Counter
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import time
import uuid
import xml.etree.ElementTree as ET

from compiler.driver import ROOT
from compiler.lower import Rejected
from tools.m0.acquire import PINS, acquire
from tools.m0.mirror import files, mirror, tree_digest, versions
from tools.m0.report import impact
from tools.m0.run_lab import IMAGE, RUNTIME, launch


def svn_read(pin, *args):
    with tempfile.TemporaryDirectory() as config:
        return subprocess.check_output(
            ['svn', '--non-interactive', '--no-auth-cache', '--config-dir', config, *args, pin['url']],
            timeout=60,
            stderr=subprocess.DEVNULL,
        )


def change_time(pin):
    date = svn_read(pin, 'propget', '--revprop', '-r', str(pin['revision']), 'svn:date')
    changed = datetime.fromisoformat(date.decode('ascii').strip())
    if changed.tzinfo is None:
        raise Rejected('missing_revision_time')
    return changed.astimezone(UTC)


def head(pin):
    raw = svn_read(pin, 'info', '--xml', '-r', 'HEAD')
    entry = ET.fromstring(raw).find('entry')
    if (
        entry is None
        or entry.findtext('url') != pin['url']
        or entry.findtext('repository/uuid') != pin['uuid']
    ):
        raise Rejected('unexpected_repository')
    current = int(entry.get('revision'))
    if current < pin['revision']:
        raise Rejected('revision_regression')
    return current


def poll(pin):
    start = time.monotonic_ns()
    current = head(pin)
    return dict(
        pinned=pin['revision'],
        current=current,
        requires_review=current != pin['revision'],
        poll_ns=time.monotonic_ns() - start,
    )


@dataclass(frozen=True)
class Snapshot:
    source: Path
    replica: Path
    pin: dict

    @property
    def fixture(self):
        return re.fullmatch(r'svn://127\.0\.0\.1(?::[0-9]+)?/fixture', self.pin['url']) is not None

    def verify(self, store):
        p = self.pin
        if (
            not re.fullmatch('[0-9a-f]{64}', p['sha256'])
            or type(p['revision']) is not int
            or type(p['files']) is not int
            or p['files'] < 1
        ):
            raise Rejected('missing_pin')
        receipt = mirror(
            self.source,
            self.replica,
            store,
            p['url'],
            p['uuid'],
            p['revision'],
            p['sha256'],
        )
        if any(receipt[key] != p[key] for key in p):
            raise Rejected('mirror_mismatch')
        return receipt

    def checked_files(self):
        inventory = files(self.source)
        if tree_digest(inventory) != self.pin['sha256'] or len(inventory) != self.pin['files']:
            raise Rejected('snapshot_changed')
        return inventory


def require_pin(pin):
    approved = json.loads(PINS.read_bytes())['trunk']
    if (
        type(pin) is not dict
        or pin.keys() not in (approved.keys(), approved.keys() - {'git', 'ref'})
        or type(pin['revision']) is not int
        or type(pin['files']) is not int
        or pin['files'] < 1
        or not isinstance(pin['sha256'], str)
        or not re.fullmatch('[0-9a-f]{64}', pin['sha256'])
    ):
        raise Rejected('missing_pin')
    if (
        any(pin[k] != approved[k] for k in ('url', 'uuid'))
        or pin['revision'] < approved['revision']
        or (pin['revision'] == approved['revision'] and any(pin[k] != approved[k] for k in pin))
    ):
        raise Rejected('unexpected_repository')


def checkout(cache, pin):
    require_pin(pin)
    cache = cache.resolve()
    if cache.is_relative_to(ROOT) or (cache.exists() and cache.stat().st_mode & 0o077):
        raise Rejected('private_cache_required')
    if not cache.exists():
        acquire(cache, {'trunk': pin})
    snapshot = Snapshot(cache / 'full/trunk', cache / 'replica/trunk', pin)
    if versions(cache, 'trunk', pin).keys() != snapshot.checked_files().keys():
        raise Rejected('missing_files')
    return snapshot


def index(snapshot, classes, empty):
    sources = snapshot.source / 'src'
    if not sources.is_dir():
        raise Rejected('missing_source_root')
    result = subprocess.run(
        ['java', '-Xmx1g', '-cp', classes, 'Impact', sources, empty, empty],
        capture_output=True,
        timeout=180,
    )
    if result.returncode:
        raise Rejected('unresolved_dependency')
    return parse_index(result.stdout)


def parse_index(data):
    table = {}
    for line in data.decode('utf-8').splitlines():
        name, path, digest, dependencies = line.split('\t')
        if name in table or not re.fullmatch('[0-9a-f]{64}', digest):
            raise Rejected('ambiguous_class')
        table[name] = ('src/' + path, digest, frozenset(dependencies.split(',')) - {''})
    if not table:
        raise Rejected('empty_index')
    # The fixed lab class path can still contain classes retired before both revisions.
    for _, _, dependencies in table.values():
        for target in dependencies:
            if target.startswith(('jd.plugins.', 'org.jdownloader.plugins.')) and target not in table:
                raise Rejected('unresolved_dependency')
    return table


def official_index(cache, snapshot):
    location = cache / ('impact-' + uuid.uuid4().hex)
    launch(cache, 'impact', location, candidate=(snapshot.source, snapshot.pin['sha256']))
    return parse_index((location / 'impact.tsv').read_bytes())


def fixture_indices(old, new):
    with tempfile.TemporaryDirectory() as tmp:
        classes = Path(tmp)
        empty = classes / 'empty'
        empty.mkdir()
        subprocess.run(
            [
                'javac',
                '-proc:none',
                '-encoding',
                'UTF-8',
                '-Xlint:all',
                '-Werror',
                '-d',
                classes,
                ROOT / 'tools/m0/lab/Impact.java',
            ],
            check=True,
            timeout=60,
        )
        return [index(s, classes, empty) for s in (old, new)]


def compare(old, new, store, *, lab=None):
    if any(old.pin[k] != new.pin[k] for k in ('url', 'uuid')) or old.pin['revision'] >= new.pin['revision']:
        raise Rejected('unexpected_revision')
    mirrors = [s.verify(store) for s in (old, new)]
    before, after = old.checked_files(), new.checked_files()
    changed_files = {p for p in before.keys() | after.keys() if before.get(p) != after.get(p)}
    if any(not p.startswith('src/') or not p.endswith('.java') for p in changed_files):
        raise Rejected('non_java_change')
    isolated = lab is not None or not old.fixture
    if isolated:
        if lab is None:
            raise Rejected('offline_lab_required')
        a, b = [official_index(lab, s) for s in (old, new)]
    else:
        a, b = fixture_indices(old, new)
    old.checked_files()
    new.checked_files()
    added, deleted = b.keys() - a.keys(), a.keys() - b.keys()
    modified = {name for name in a.keys() & b.keys() if a[name] != b[name]}
    changed = added | deleted | modified
    paths = {row[0] for table in (a, b) for row in table.values()}
    if changed_files - paths:
        raise Rejected('unindexed_change')
    if deleted.intersection(dep for _, _, deps in b.values() for dep in deps):
        raise Rejected('unresolved_dependency')
    semantic_paths = {table[c][0] for table in (a, b) for c in changed if c in table}
    reverse = defaultdict(set)
    for table in (a, b):
        for name, (_, _, dependencies) in table.items():
            for target in dependencies:
                reverse[target].add(name)
    affected = set(changed)
    for name in changed:
        affected.update(impact(reverse, name))

    # An unclassified new plugin still needs a decision, even without a conversion recipe.
    def plugins(table):
        return {
            name
            for name, (path, _, _) in table.items()
            if path.startswith(('src/jd/plugins/hoster/', 'src/jd/plugins/decrypter/'))
        }

    previous, current = plugins(a), plugins(b)
    return dict(
        mirrors=mirrors,
        added=sorted(added),
        deleted=sorted(deleted),
        modified=sorted(modified),
        changed_files=len(changed_files),
        rights_review=sorted(changed_files),
        raw_only=sorted(changed_files - semantic_paths),
        environment=dict(image=IMAGE, runtime=RUNTIME) if isolated else dict(fixture=True),
        affected=sorted(affected),
        retire=sorted(previous - current),
        rebuild={name: b[name][0] for name in sorted(affected & current)},
    )


def synchronize(old, new, store, rebuild, *, lab=None, changed_at=None):
    """The controller supplies an isolated converter and its independently reviewed oracle."""
    started = time.monotonic_ns()
    report = compare(old, new, store, lab=lab)
    results = {}
    outcomes, rebuild_ns = Counter(), Counter()
    for owner, name in report['rebuild'].items():
        attempt = time.monotonic_ns()
        try:
            results[owner] = rebuild(owner, name, new)
        except Rejected as failure:
            results[owner] = dict(status='held', reason=failure.reason)
        row = results[owner]
        reason = row.get('status')
        if reason == 'held':
            reason = row.get('reason', 'unmeasured')
        elif reason != 'tested':
            reason = 'unmeasured'
        outcomes[reason] += 1
        rebuild_ns[reason] += time.monotonic_ns() - attempt
    new.checked_files()
    report.update(
        results=results, elapsed_ns=time.monotonic_ns() - started,
        outcomes=dict(outcomes), rebuild_ns=dict(rebuild_ns),
    )
    if changed_at is not None:
        generated = datetime.now(UTC)
        measured = any(r.get('status') == 'tested' for r in results.values()) and generated >= changed_at
        report.update(
            upstream_at=changed_at.isoformat(),
            finished_at=generated.isoformat(),
            tracking_ms=(generated - changed_at) // timedelta(milliseconds=1) if measured else None,
        )
    return report


def follow(lab, before, after, old_pin, new_pin, store, recipes):
    """Trusted private controller entry. Credentials and approvals never come from SVN."""
    from compiler.crawler import Crawlers

    start = time.monotonic_ns()
    detected = datetime.now(UTC).isoformat()
    require_pin(old_pin)
    require_pin(new_pin)
    if old_pin['revision'] >= new_pin['revision'] or before.resolve() == after.resolve():
        raise Rejected('unexpected_revision')
    lab = lab.resolve()
    if (
        lab.is_relative_to(ROOT)
        or lab.stat().st_mode & 0o077
        or store.parent.resolve() != lab
        or store.is_symlink()
        or os.name != 'posix'
        or any(p.resolve().is_relative_to(ROOT) for p in (before, after))
    ):
        raise Rejected('private_cache_required')
    if head(old_pin) < new_pin['revision']:
        raise Rejected('unexpected_revision')
    changed = change_time(new_pin)
    old, new = checkout(before, old_pin), checkout(after, new_pin)
    with tempfile.TemporaryDirectory(dir=lab) as scratch:
        report = synchronize(
            old, new, store, Crawlers(Path(scratch), recipes, lab=lab), lab=lab, changed_at=changed
        )
    report.update(poll_started=detected, elapsed_ns=time.monotonic_ns() - start)
    return report


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('project', choices=sorted(json.loads(PINS.read_bytes())))
    args = parser.parse_args()
    pin = json.loads(PINS.read_bytes())[args.project]
    print(json.dumps(dict(project=args.project, **poll(pin))))
