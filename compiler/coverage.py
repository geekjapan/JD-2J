"""Rebuild the private M10 ledger and compare packaged inspectors to the pinned Java observations."""

import argparse
from collections import Counter, defaultdict
from hashlib import sha256
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
from urllib.parse import urlsplit

from compiler import batch, lab
from compiler.driver import ROOT
from compiler.lower import ROUTES, Rejected
from tools.m0.report import CALL, component, rows


def check(case, base):
    job = case['job']
    url = lab.fixture_url(case)
    uri = urlsplit(url)
    request = dict(method=ROUTES[job][1], url=url, replay=lab.exchanges(case))
    if job in ('host', 'crawl'):
        origins, _ = lab.inputs(job)
        origins.remove(f'{uri.scheme}://{uri.netloc}')
        choices = [o for o in origins if o.startswith(('https' if job == 'crawl' else uri.scheme) + '://')]
        if len(choices) != 1:
            raise Rejected('ambiguous_output_origin')
        request['output_origin'] = choices[0]
    if job == 'host':
        request['file'] = dict(
            base=base,
            group=case['spaceid'],
            object=case['fileid'] or '',
            version=case['versionid'],
            name=case['directname'],
            size=case['directsize'],
            previous_name=case.get('filename', ''),
        )
        if case.get('size') is not None:
            request['file']['previous_size'] = case['size']
    return request


def execute(binary, runtime, request):
    try:
        proc = subprocess.run(
            [binary, 'inspect', '-runtime', runtime],
            env={'PATH': '', 'JAVA_HOME': ''},
            input=json.dumps(request).encode(),
            capture_output=True,
            timeout=15,
        )
        output = proc.stdout
        fault = None
        if proc.returncode:
            code = proc.stderr.strip().decode('ascii', errors='replace')
            fault = code if code in ('different_cookie', 'different_requests') else 'runtime_' + code
            if proc.returncode != 1 or output or fault not in lab.FAULTS:
                fault = 'runtime_exit'
    except OSError:
        return dict(fault='not-started')
    except subprocess.TimeoutExpired as error:
        output, fault = error.stdout, 'runtime_timeout'
    if not output:
        return dict(fault=fault or 'runtime_invalid_output')
    try:
        result = lab.read_observation(output, packaged=True)
    except (ValueError, RecursionError):
        return dict(fault='runtime_unsafe_result')
    if (
        not isinstance(result, dict)
        or result.pop('transfer_allowed', None) is not False
        or result.pop('replay', None) is not True
    ):
        return dict(fault='runtime_unsafe_result')
    if fault:
        return dict(fault=fault)
    try:
        job = next(k for k, route in ROUTES.items() if route[1] == request['method'])
        observed = lab.convert(job, result)
        if (
            (job == 'host' and result['cookie'])
            or (job != 'host' and result['exclusive'])
            or (job == 'crawl' and result['available'])
            or (
                job == 'retry'
                and (not result['follow'] or result['available'] != (observed['error'] is None))
            )
        ):
            return dict(fault='runtime_invalid_output')
        return observed
    except (KeyError, TypeError, ValueError, RecursionError):
        return dict(fault='runtime_invalid_output')


def compare(inspector, base, oracles):
    observations, failures = {}, {}
    stopped = False
    for rt in batch.RUNTIMES:
        observed = observations[rt] = {}
        if oracles[rt] is None:
            failures[rt] = {name: ['not-run'] for name in lab.replay.CASES}
            continue
        for name, case in lab.replay.CASES.items():
            if stopped:
                break
            result = execute(inspector, rt, check(case, base))
            if 'fault' not in result and not lab.differential.complete(name, result, metadata=True):
                result = dict(fault='runtime_invalid_output')
            observed[name] = result
            stopped = result.get('fault') == 'runtime_unsafe_result'
        failures[rt] = lab.differences(oracles[rt], observed)
    return observations, failures


def call_positions(node):
    if isinstance(node, list) and node:
        if node[0] in ('METHOD_INVOCATION', 'NEW_CLASS'):
            yield node[1]
        for child in node[3:]:
            yield from call_positions(child)


def selected_calls(comparison, records, positions=None):
    chosen = {}
    for owner, (job, _) in lab.ENTRIES.items():
        selections = []
        for runtime in batch.RUNTIMES:
            artifact = records[owner]['variants'][runtime]['artifact']
            if not artifact:
                continue
            folder = comparison.with_name(comparison.name + '-' + runtime)
            source = records[owner]['source']
            blob = (folder / Path(*owner.split('.')[-2:]).with_suffix('.typed')).read_bytes()
            if sha256(blob).hexdigest() != artifact['hashes'].get('typed'):
                raise Rejected('dependency_mismatch')
            typed = json.loads(blob)
            methods = batch.read(folder / 'converted' / job / 'analysis.json')['methods']
            if (
                typed[:4] != ['typed/1', 'r' + str(source['revision']), owner, source['sha256']]
                or [dict(name=m[0], at=m[3], signature=m[4], dependencies=m[5]) for m in typed[4]] != methods
                or [m['name'] for m in methods] != records[owner]['scope']['methods']
            ):
                raise Rejected('dependency_mismatch')
            if positions is not None:
                calls = Counter(pos for method in typed[4] for pos in call_positions(method[2]))
                if positions.setdefault(owner, calls) != calls:
                    raise Rejected('dependency_mismatch')
            selections.append({d for m in methods for d in m['dependencies'] if '(' in d})
        if len(selections) == 2 and selections[0] != selections[1]:
            raise Rejected('dependency_mismatch')
        chosen[owner] = selections[0] if selections else set()
    return chosen


def references(records, edges, selected):
    uses = defaultdict(set)
    for edge in edges:
        owner = edge['source']
        if owner in records and edge['kind'] in CALL:
            uses[owner].add(edge['target'] + '#' + edge['method'])
    for owner, row in records.items():
        row['api_surface'] = sorted(uses[owner])
        covered = selected.get(owner, set())
        if not covered <= {s.replace('#', '.', 1) for s in uses[owner]}:
            raise Rejected('dependency_mismatch')
        row['scoped_references'] = sorted(s for s in uses[owner] if s.replace('#', '.', 1) in covered)


def classify(row, attempts):
    scope = row['scope']
    unsupported, errors, differences, missing = [], [], [], []
    if scope:
        for runtime in batch.RUNTIMES:
            expected = scope['cases']
            variant = row['variants'][runtime]
            if not expected or len(set(expected)) != len(expected) or set(variant['cases']) != set(expected):
                raise Rejected('comparison_mismatch')
            for name in expected:
                trial = variant['cases'][name]
                diff = trial['differences']
                if trial['status'] != lab.case_status(diff):
                    raise Rejected('comparison_mismatch')
                for source, problems in (
                    ('translated', diff),
                    ('packaged', attempts[runtime].get(name, [])),
                ):
                    if not problems:
                        continue
                    mark = [source, runtime, name, problems]
                    if problems in (['not-run'], ['not-started']):
                        missing.append(mark)
                    elif problems in (['unsupported'], ['runtime_unsupported']):
                        unsupported.append(mark)
                    elif any(p.startswith('runtime_') for p in problems):
                        errors.append(mark)
                    else:
                        differences.append(mark)
    status = 'unmeasured'
    if scope:
        status = 'partial'
        if missing:
            status = 'not-run'
        if errors:
            status = 'error'
        if unsupported:
            status = 'unsupported'
        if differences:
            status = 'different'
    return dict(
        status=status,
        full_class='unmeasured',
        java_required='unmeasured',
        redistribution=row['redistribution'],
        gaps=row['gaps'],
        api_families=sorted({component(s.split('#')[0]) for s in row['api_surface']}),
        unsupported=unsupported,
        execution_errors=errors,
        semantic_differences=differences,
        not_run=missing,
    )


def summarize(records, failures):
    counts, levels, signals, gaps, families, kinds = (Counter() for _ in range(6))
    surface, scoped = set(), set()
    for row in records.values():
        surface.update(row['api_surface'])
        scoped.update(row['scoped_references'])
        evidence = row['coverage'] = classify(row, failures)
        counts[evidence['status']] += 1
        kinds[row['kind']] += 1
        levels[row['level']] += 1
        signals.update(set(row['signals']))
        gaps.update(set(row['gaps']))
        families.update(evidence['api_families'])
    return dict(
        candidates=len(records),
        kinds=kinds,
        levels=levels,
        features=counts,
        api_classes=families,
        signatures=dict(total=len(surface), in_selected_methods=len(scoped), outside=len(surface - scoped)),
        classes_with_other_calls=sum(
            bool(set(r['api_surface']).difference(r['scoped_references'])) for r in records.values()
        ),
        risk_signals=signals,
        test_gaps=gaps,
        full_class_unmeasured=sum(r['coverage']['full_class'] == 'unmeasured' for r in records.values()),
        java_required_unmeasured=sum(
            r['coverage']['java_required'] == 'unmeasured' for r in records.values()
        ),
        held=sum(r['redistribution'] == 'HOLD' for r in records.values()),
        unsupported=sum(bool(r['coverage']['unsupported']) for r in records.values()),
        execution_errors=sum(bool(r['coverage']['execution_errors']) for r in records.values()),
        not_run=sum(bool(r['coverage']['not_run']) for r in records.values()),
        semantic_differences=sum(bool(r['coverage']['semantic_differences']) for r in records.values()),
    )


def private_input(cache, path, *, tree=False):
    if path == cache or not path.is_relative_to(cache) or path.resolve() != path:
        raise Rejected('private_inputs_required')
    pending = [path]
    while pending:
        item = pending.pop()
        info = item.lstat()
        if info.st_mode & (0o077 if item == path else 0o022) or (
            hasattr(os, 'geteuid') and info.st_uid != os.geteuid()
        ):
            raise Rejected('private_inputs_required')
        if tree and stat.S_ISDIR(info.st_mode):
            pending.extend(item.iterdir())
        elif (tree and item == path) or not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
            raise Rejected('private_inputs_required')


def baseline(cache, inventory, ledger, edges, comparison, positions=None):
    for path in (inventory, ledger, edges):
        private_input(cache, path)
    private_input(cache, comparison, tree=True)
    pins = batch.read(batch.DATA / 'plugins.json')
    hashes = pins['sha256']
    snap = batch.read(ROOT / 'upstream/manifests/snapshots.json')['trunk']
    items = list(batch.checked_rows(inventory, hashes['inventory.jsonl']))
    rights = [
        entry for entry in batch.checked_rows(ledger, hashes['rights.jsonl']) if entry['project'] == 'trunk'
    ]
    records = batch.inventory(items, rights, snap, pins['candidates'])
    if batch.digest(edges) != hashes['edges.tsv']:
        raise Rejected('snapshot_mismatch')
    oracles = {}
    for rt in batch.RUNTIMES:
        folder = comparison.with_name(comparison.name + '-' + rt)
        private_input(cache, folder, tree=True)
        oracles[rt] = batch.evaluate(rt, folder, records)
    if batch.read(comparison / 'index.json') != dict(
        schema='1.0',
        snapshot=snap,
        inputs={k: hashes[k] for k in ('inventory.jsonl', 'rights.jsonl')},
        records=records,
    ):
        raise Rejected('comparison_mismatch')
    references(records, rows(edges), selected_calls(comparison, records, positions))
    if batch.digest(edges) != hashes['edges.tsv']:
        raise Rejected('snapshot_mismatch')
    return records, oracles, snap, hashes, items, rights


def run(cache, inventory, ledger, edges, comparison, inspector, digest, settings, destination):
    os.umask(0o077)
    cache = cache.resolve()
    if (
        cache.is_relative_to(ROOT)
        or ROOT.is_relative_to(cache)
        or cache.stat().st_mode & 0o077
        or destination.parent != cache
        or destination.exists()
        or destination.is_symlink()
        or not inspector.is_absolute()
        or inspector.is_symlink()
        or not inspector.is_file()
        or batch.digest(inspector) != digest
    ):
        raise Rejected('private_inputs_required')
    private_input(cache, settings)
    settings_hash = batch.digest(settings)
    opts = batch.read(settings)
    records, oracles, snap, hashes, _, _ = baseline(cache, inventory, ledger, edges, comparison)
    if batch.read(settings) != opts or batch.digest(inspector) != digest:
        raise Rejected('comparison_mismatch')
    observations, failures = compare(inspector, opts['base'], oracles)
    if batch.digest(inspector) != digest or batch.digest(settings) != settings_hash:
        raise Rejected('comparison_mismatch')
    summary = summarize(records, failures)
    data = dict(
        schema='1.0',
        snapshot=snap,
        inspector=digest,
        settings=settings_hash,
        edges=hashes['edges.tsv'],
        records=records,
        observed=observations,
        failures=failures,
        summary=summary,
    )
    with destination.open('x', encoding='utf-8', newline='\n') as out:
        json.dump(data, out, sort_keys=True, indent=2)
        out.write('\n')
    if summary['features']['partial'] != len(lab.ENTRIES) or any(failures.values()):
        raise Rejected('incomplete_native_coverage')
    return summary


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__, exit_on_error=False)
    for name in (
        'cache',
        'inventory',
        'ledger',
        'edges',
        'comparison',
        'inspector',
        'settings',
        'destination',
    ):
        parser.add_argument(name, type=Path)
    parser.add_argument('--digest', required=True)
    try:
        print(json.dumps(run(**vars(parser.parse_args())), sort_keys=True))
    except Rejected as error:
        sys.exit(error.reason)
    except (
        argparse.ArgumentError,
        OSError,
        LookupError,
        ValueError,
        TypeError,
        AttributeError,
        RecursionError,
    ):
        sys.exit('invalid_coverage_input')
