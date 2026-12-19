"""Reclassify the pinned inventory, then run both approved private comparisons."""

import argparse
from collections import Counter
from hashlib import sha256
import json
import os
from pathlib import Path
import sys

from compiler import lab, review
from compiler.driver import ROOT
from compiler.lower import ROUTES, Rejected
from tools.m0.report import classify

DATA = ROOT / 'docs/verification/data'
RUNTIMES = ('dsl', 'wasm')


def read(path):
    return json.loads(path.read_bytes())


def digest(path):
    return sha256(path.read_bytes()).hexdigest()


def checked_rows(path, expected):
    if path.is_symlink() or not path.is_file() or path.stat().st_mode & 0o077:
        raise Rejected('private_inputs_required')
    raw = path.read_bytes()
    if sha256(raw).hexdigest() != expected:
        raise Rejected('snapshot_mismatch')
    return map(json.loads, raw.splitlines())


def inventory(items, ledger, pin, expected):
    rights = {}
    for row in ledger:
        if row['project'] != 'trunk':
            continue
        if row['path'] in rights or row['uuid'] != pin['uuid'] or row['revision'] != pin['revision']:
            raise Rejected('ledger_mismatch')
        rights[row['path']] = row
    records = {}
    for item in items:
        if item['status'] != 'candidate':
            continue
        owner = item['class']
        row = rights.get(item['ledger_path'])
        if (
            not row
            or owner in records
            or item['ledger_path'] != 'src/' + item['file']
            or item['rights'] != 'HOLD'
            or row['redistribution'] != 'HOLD'
            or any(item[k] != row[k] for k in ('sha256', 'revision', 'last_change'))
        ):
            raise Rejected('inventory_mismatch')
        level, reason = classify(bool(item['entries']), item['branches'], set(item['signals']))
        if (item['level'], item['reason']) != (level, reason):
            raise Rejected('classification_changed')
        review = row['review']
        if owner in lab.ENTRIES:
            job, methods = lab.ENTRIES[owner]
            if review['translation'] != methods or review['compatibility'] != 'isolated-sample':
                raise Rejected('license_restriction')
            scope = dict(
                feature=ROUTES[job][1],
                methods=methods,
                cases=sorted(k for k, v in lab.replay.CASES.items() if v['job'] == job),
            )
            reasons = ['other-functions-not-tested']
        else:
            if review['translation'] != 'HOLD':
                raise Rejected('unexpected_translation_scope')
            scope = None
            reasons = ['translation-hold', 'no-comparison-cases']
            if review['compatibility'] == 'isolated-sample':
                reasons.append('compatibility-only')
            if not item['entries']:
                reasons.append('not-registered')
        records[owner] = dict(
            source={k: item[k] for k in ('sha256', 'revision', 'last_change')},
            kind=item['kind'],
            domains=sorted({e['name'] for e in item['entries']}),
            level=level,
            basis=reason,
            signals=item['signals'],
            scope=scope,
            gaps=reasons,
            redistribution='HOLD',
            full_class='unmeasured',
            variants={},
        )
    if len(records) != expected or not lab.ENTRIES.keys() <= records.keys():
        raise Rejected('incomplete_inventory')
    return records


def product(folder, runtime, owner, record):
    job, _ = lab.ENTRIES[owner]
    directory = folder / 'converted' / job
    if not (directory / 'analysis.json').exists():
        return None
    report = read(directory / 'analysis.json')
    names = {'ir': 'plugin.ir.json', 'dsl': 'plugin.yaml'}
    if runtime == 'wasm':
        names['wasm'] = 'plugin.wasm'
    inputs = {k: (directory / name).read_bytes() for k, name in names.items()}
    hashes = {k: sha256(value).hexdigest() for k, value in inputs.items()}
    hashes['typed'] = digest(folder / Path(*owner.split('.')[-2:]).with_suffix('.typed'))
    program = json.loads(inputs['ir'])
    manifest = program['manifest']
    if (
        any(hashes[k] != report.get(k) for k in hashes)
        or report['source'] != record['source']['sha256']
        or report['redistribution'] != 'HOLD'
        or [m['name'] for m in report['methods']] != record['scope']['methods']
        or program != json.loads(inputs['dsl'])
        or manifest['source']['sha256'] != report['source']
        or manifest['source']['revision'] != 'r' + str(record['source']['revision'])
        or manifest['methods'] != [record['scope']['feature']]
    ):
        raise Rejected('product_mismatch')
    return dict(
        version=manifest['version'],
        api=manifest['api'],
        hashes=hashes,
        manifest=dict(manifest, runtime=runtime),
    )


def oracle(folder):
    pinned = (folder / 'java.json').read_bytes()
    if sha256(pinned).hexdigest() != read(DATA / 'comparison.json')['hashes']['java.json']:
        raise Rejected('reference_mismatch')
    expected = json.loads(pinned)
    for name, case in lab.replay.CASES.items():
        if case['job'] != 'host':
            continue
        plan = expected[name]['plan']
        expected[name]['metadata'] = dict(
            name=plan['filename'] if plan else None, size=plan['size'] if plan else None
        )
    raw = (folder / 'java-observed.json').read_bytes()
    if raw != (json.dumps(expected, sort_keys=True, indent=2) + '\n').encode():
        raise Rejected('reference_mismatch')
    return expected


def evaluate(runtime, folder, records):
    summary = read(folder / 'summary.json')
    cases = lab.replay.CASES
    errors = summary['failures']
    rejected = summary['rejected']
    if (
        summary['runtime'] != runtime
        or summary['outcomes'].keys() != cases.keys()
        or summary['seed'] != lab.replay.SEED
        or summary['epoch'] != lab.replay.CLOCK
        or errors.keys() - cases.keys()
        or rejected.keys() - {j for j, _ in lab.ENTRIES.values()}
    ):
        raise Rejected('comparison_mismatch')
    attempts = {}
    reference = None
    if (folder / 'observed.json').exists():
        reference = oracle(folder)
        observed = read(folder / 'observed.json')
        if lab.differences(reference, observed) != errors:
            raise Rejected('observation_mismatch')
        attempts = read(folder / 'attempts.json')
        if not isinstance(attempts, dict) or attempts.keys() - cases.keys():
            raise Rejected('unexpected_attempt')
    elif (
        not rejected
        or rejected != lab.failure(folder)
        or any((folder / name).exists() for name in ('java.json', 'java-observed.json', 'attempts.json'))
        or any(
            errors.get(name) != ['unsupported' if case['job'] in rejected else 'not-run']
            for name, case in cases.items()
        )
    ):
        raise Rejected('missing_observations')
    for owner, (job, _) in lab.ENTRIES.items():
        row = records[owner]
        artifact = product(folder, runtime, owner, row)
        refusal = rejected.get(job)
        states = {}
        for name in row['scope']['cases']:
            diff = errors.get(name)
            state = lab.case_status(diff)
            if state != summary['outcomes'][name] or (not artifact and state in ('equal', 'different')):
                raise Rejected('invalid_case_status')
            if name in attempts or state in ('equal', 'different'):
                if not artifact or attempts.get(name) != {k: artifact['hashes'][k] for k in {'dsl', runtime}}:
                    raise Rejected('executed_artifact_mismatch')
            states[name] = dict(status=state, differences=diff or [])
        if artifact and refusal:
            raise Rejected('conflicting_outcomes')
        if artifact and reference is None:
            raise Rejected('missing_observations')
        row['variants'][runtime] = assessment(artifact, refusal, states)
    return reference


def assessment(artifact, refusal, states):
    results = {v['status'] for v in states.values()}
    if not states or not results <= {'different', 'unsupported', 'not-run', 'equal'}:
        raise Rejected('invalid_case_status')
    state = next(k for k in ('different', 'unsupported', 'not-run', 'equal') if k in results)
    return dict(
        translation='generated' if artifact else 'refused' if refusal else 'not-run',
        refusal=refusal,
        artifact=artifact,
        cases=states,
        status=state,
        intervention='review'
        if refusal or state in ('different', 'unsupported')
        else ('unknown' if state == 'not-run' else 'none'),
    )


def summarize(records, updates=None):
    scoped = [row for row in records.values() if row['scope']]
    metrics = {}
    for runtime in RUNTIMES:
        variants = [row['variants'][runtime] for row in scoped]
        statuses = Counter(v['status'] for v in variants)
        statuses['not-run'] += len(records) - len(scoped)
        counts = Counter(c['status'] for v in variants for c in v['cases'].values())
        metrics[runtime] = dict(
            eligible=len(scoped),
            translation=Counter(v['translation'] for v in variants),
            classes=statuses,
            cases=counts,
            executed=counts['equal'] + counts['different'],
            intervention=Counter(v['intervention'] for v in variants),
            features={
                name: Counter(
                    row['variants'][runtime]['status'] for row in scoped if row['scope']['feature'] == name
                )
                for name in sorted({row['scope']['feature'] for row in scoped})
            },
        )
    return dict(
        candidates=len(records),
        levels=Counter(r['level'] for r in records.values()),
        gaps=Counter(g for r in records.values() for g in r['gaps']),
        full_class_unmeasured=len(records),
        held=len(records),
        selected_features_passed=sum(
            any(v['status'] == 'equal' for v in row['variants'].values()) for row in scoped
        ),
        java_required_confirmed=0,
        java_required_unmeasured=len(records),
        intervention=review.intervention({} if updates is None else updates),
        variants=metrics,
    )


def run(cache, ledger, items, dest):
    os.umask(0o077)
    if (
        cache.is_relative_to(ROOT)
        or ROOT.is_relative_to(cache)
        or cache.stat().st_mode & 0o077
        or ledger.parent != cache
        or not items.resolve().is_relative_to(cache)
        or dest.parent != cache
        or any(
            p.exists() or p.is_symlink()
            for p in [dest, *(dest.with_name(dest.name + '-' + r) for r in RUNTIMES)]
        )
    ):
        raise Rejected('private_fresh_run_required')
    pins = read(DATA / 'plugins.json')
    hashes = {k: pins['sha256'][k] for k in ('inventory.jsonl', 'rights.jsonl')}
    pin = read(ROOT / 'upstream/manifests/snapshots.json')['trunk']
    records = inventory(
        checked_rows(items, hashes['inventory.jsonl']),
        checked_rows(ledger, hashes['rights.jsonl']),
        pin,
        pins['candidates'],
    )
    dest.mkdir(mode=0o700)
    for runtime in RUNTIMES:
        directory = dest.with_name(dest.name + '-' + runtime)
        try:
            lab.run(cache, ledger, directory, runtime)
        except Rejected as error:
            if error.reason != 'incomplete_comparison':
                raise
        evaluate(runtime, directory, records)
    summary = summarize(records)
    for file, data in [
        ('index', dict(schema='1.0', snapshot=pin, inputs=hashes, records=records)),
        ('summary', summary),
    ]:
        with (dest / (file + '.json')).open('x', encoding='utf-8', newline='\n') as output:
            json.dump(data, output, sort_keys=True, indent=2)
            output.write('\n')
    if any(m['classes']['equal'] != m['eligible'] for m in summary['variants'].values()):
        raise Rejected('incomplete_batch')
    return summary


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ('cache', 'ledger', 'inventory', 'output'):
        parser.add_argument(name, type=Path)
    args = parser.parse_args()
    try:
        print(
            json.dumps(
                run(
                    args.cache.resolve(),
                    args.ledger.absolute(),
                    args.inventory.absolute(),
                    args.output.absolute(),
                ),
                sort_keys=True,
            )
        )
    except Rejected as error:
        sys.exit(str(error))
    except (OSError, KeyError, ValueError, TypeError):
        sys.exit('invalid_batch_input')
