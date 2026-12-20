"""Rank the pinned private inventory and count direct calls separately from inherited code."""

import argparse
from collections import Counter, defaultdict
import json
import os
from pathlib import Path
import sys

from compiler import batch, coverage
from compiler.driver import ROOT
from compiler.lower import Rejected
from tools.m0.report import CALL, component, rows

BASES = {'jd.plugins.PluginForHost', 'jd.plugins.PluginForDecrypt'}


def review(item, row, source):
    if source != row['sha256'] or item['sha256'] != source or row['redistribution'] != 'HOLD':
        raise Rejected('rights_mismatch')
    marked = (
        row['markers'] == ['GPL-3.0-or-later']
        and bool(row['claims'])
        and row['review']['pending'] == ['distribution-scope-and-compatibility']
    )
    return dict(
        inspection=row['review']['inspection'],
        markers=row['markers'],
        copyright_lines=row['copyright_lines'],
        notice=row['review']['notice'],
        pending=row['review']['pending'],
        source_review=row['review']['source_review'],
        previous=row['review']['translation'],
        decision='needs-method-review' if marked else 'rights-hold',
        redistribution='HOLD',
    )


def ancestry(owner, parents):
    chain = []
    while owner in parents:
        owner = parents[owner]
        if owner in chain:
            raise Rejected('inheritance_cycle')
        chain.append(owner)
        if owner in BASES:
            break
    return chain


def analyze(records, edges, positions):
    parents = {}
    sites = defaultdict(Counter)
    baseline = defaultdict(Counter)
    unresolved = defaultdict(Counter)
    for edge in edges:
        source, kind = edge['source'], edge['kind']
        if kind == 'extends':
            if parents.setdefault(source, edge['target']) != edge['target']:
                raise Rejected('ambiguous_parent')
        elif kind.startswith('unresolved-'):
            unresolved[source][kind] += 1
        elif kind in CALL:
            sig = edge['target'] + '#' + edge['method']
            sites[source][sig] += 1
            if source in positions:
                point = ':'.join(edge['position'].rsplit(':', 2)[-2:])
                if point in positions[source]:
                    baseline[source][sig] += 1
                    positions[source][point] -= 1
    signatures = defaultdict(Counter)
    for owner, row in records.items():
        if (
            sorted(sites[owner]) != row['api_surface']
            or sorted(baseline[owner]) != row['scoped_references']
            or any(positions.get(owner, {}).values())
        ):
            raise Rejected('dependency_mismatch')
        chain = row['parents'] = ancestry(owner, parents)
        row['parent_calls'] = sorted({s for p in chain if p not in BASES for s in sites[p]})
        row['calls'] = sum(sites[owner].values())
        row['baseline_calls'] = sum(baseline[owner].values())
        row['unresolved'] = dict(unresolved[owner])
        for sig, count in sites[owner].items():
            scoped = baseline[owner][sig]
            freq = signatures[sig]
            freq['sites'] += count
            freq['classes'] += 1
            freq['baseline_sites'] += scoped
            freq['baseline_classes'] += scoped > 0
            freq['outside_sites'] += count - scoped
            freq['outside_classes'] += count > scoped
            freq[row['level']] += 1
    return [
        dict(signature=sig, family=component(sig.split('#')[0]), **counts)
        for sig, counts in sorted(
            signatures.items(),
            key=lambda pair: (-pair[1]['outside_classes'], -pair[1]['outside_sites'], pair[0]),
        )
    ]


def priority(entry):
    owner, row = entry
    return (
        not row['scope'],
        row['level'],
        row['rights']['decision'] == 'rights-hold',
        len(set(row['api_surface']) | set(row['parent_calls'])),
        row['branches'],
        owner,
    )


def inspect(cache, inventory, ledger, edges, comparison):
    positions = {}
    records, oracles, snap, hashes, items, rights = coverage.baseline(
        cache, inventory, ledger, edges, comparison, positions
    )
    if not all(oracles.values()) or any(
        row['variants'][rt]['status'] != 'equal'
        for row in records.values()
        if row['scope']
        for rt in batch.RUNTIMES
    ):
        raise Rejected('incomplete_baseline')
    indexed = {i['class']: i for i in items if i['status'] == 'candidate'}
    by_path = {r['path']: r for r in rights}
    for owner, row in records.items():
        item = indexed[owner]
        path = cache / 'full/trunk' / item['ledger_path']
        if path.resolve() != path or not path.is_file():
            raise Rejected('invalid_source')
        row['branches'] = item['branches']
        row['rights'] = review(item, by_path[item['ledger_path']], batch.digest(path))
    api = analyze(records, rows(edges), positions)
    if batch.digest(edges) != hashes['edges.tsv']:
        raise Rejected('snapshot_mismatch')
    for n, (_, row) in enumerate(sorted(records.items(), key=priority), 1):
        row['rank'] = n
        row['priority'] = 'regression' if row['scope'] else row['level'] + '-' + row['rights']['decision']
    return dict(schema='survey/1', snapshot=snap, records=records, signatures=api)


def totals(data):
    records = data['records']
    levels = {}
    for row in records.values():
        freq = levels.setdefault(row['level'], Counter())
        freq[row['kind']] += 1
        freq[row['rights']['decision']] += 1
        freq['non_framework_parent'] += bool(row['parents'] and row['parents'][0] not in BASES)
        freq['prior_scope'] += bool(row['scope'])
    return dict(
        candidates=len(records),
        levels=levels,
        outside_baseline=sum(not call['baseline_sites'] for call in data['signatures']),
        mixed=sum(bool(c['baseline_sites'] and c['outside_sites']) for c in data['signatures']),
        baseline_sites=sum(c['baseline_sites'] for c in data['signatures']),
        outside_sites=sum(c['outside_sites'] for c in data['signatures']),
        baseline_classes=sum(r['baseline_calls'] > 0 for r in records.values()),
        outside_classes=sum(r['calls'] > r['baseline_calls'] for r in records.values()),
        unresolved_sites=sum(sum(r['unresolved'].values()) for r in records.values()),
        unresolved_classes=sum(bool(r['unresolved']) for r in records.values()),
        signatures=len(data['signatures']),
        direct_sites=sum(row['calls'] for row in records.values()),
    )


def private_output(cache, destination):
    if (
        cache.resolve() != cache
        or cache.is_relative_to(ROOT)
        or ROOT.is_relative_to(cache)
        or cache.stat().st_mode & 0o077
        or cache.stat().st_uid != os.getuid()
        or destination.parent != cache
        or destination.exists()
        or destination.is_symlink()
    ):
        raise Rejected('private_inputs_required')


def run(cache, inventory, ledger, edges, comparison, destination):
    os.umask(0o077)
    private_output(cache, destination)
    data = inspect(cache, inventory, ledger, edges, comparison)
    with destination.open('x', encoding='utf-8', newline='\n') as out:
        json.dump(data, out, sort_keys=True)
        out.write('\n')
    return totals(data)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__, exit_on_error=False)
    for name in ('cache', 'inventory', 'ledger', 'edges', 'comparison', 'destination'):
        parser.add_argument(name, type=Path)
    try:
        print(json.dumps(run(**vars(parser.parse_args())), sort_keys=True))
    except Rejected as error:
        sys.exit(error.reason)
    except (ValueError, OSError, LookupError, AttributeError, TypeError, RecursionError):
        sys.exit('invalid_survey_input')
