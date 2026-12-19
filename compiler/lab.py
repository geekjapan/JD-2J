"""Compare the five reviewed methods privately. No snapshots or translations go to stdout."""

import argparse
from base64 import b64encode
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory
from urllib.parse import urlsplit

from compiler.driver import ROOT, build, diagnose, generate, invoke, wasm
from compiler.lower import Rejected, translate
from tools.m0.run_lab import launch
from tools.m0.lab.evaluate import ENTRIES

sys.path.insert(0, str(ROOT / 'tools/m0/lab'))
import differential
import replay


def sources(cache, ledger):
    if ledger.parent != cache or ledger.is_symlink() or ledger.stat().st_mode & 0o077:
        raise ValueError('use a private rights audit')
    paths = {'src/' + owner.replace('.', '/') + '.java': owner for owner in ENTRIES}
    rows = {}
    with ledger.open() as file:
        for line in file:
            row = json.loads(line)
            path = row['path']
            if row['project'] != 'trunk' or path not in paths:
                continue
            owner = paths[path]
            if (
                owner in rows
                or row['revision'] != 54386
                or row['redistribution'] != 'HOLD'
                or row['review']['translation'] != ENTRIES[owner][1]
                or row['review']['compatibility'] != 'isolated-sample'
                or row['markers'] != ['GPL-3.0-or-later']
                or not row['claims']
            ):
                raise Rejected('license_restriction')
            rows[owner] = dict(
                repository='jdownloader/trunk',
                revision='r54386',
                file=path,
                sha256=row['sha256'],
                license=row['markers'][0],
                copyright=' '.join(row['claims']),
            )
    if rows.keys() != ENTRIES.keys():
        raise Rejected('missing_rights_record')
    return rows


def fixture_url(case):
    return 'https://fixture.invalid' + case['url'] if case['job'] == 'retry' else case['url']


def inputs(job):
    matches = {fixture_url(c) for c in replay.CASES.values() if c['job'] == job}
    origins = set()
    for raw in matches:
        u = urlsplit(raw)
        origins.add(f'{u.scheme}://{u.netloc}')
    if job == 'host':
        origins.update(('https://hightail.com', 'http://hightail.com'))
    if job == 'crawl':
        origins.add('https://example.invalid')
    return origins, '|'.join(map(re.escape, sorted(matches)))


def lower(cache, folder, owner, rights, exe, runtime):
    job, _ = ENTRIES[owner]
    src = (cache / 'full/trunk' / rights['file']).read_bytes()
    name = Path(*owner.split('.')[-2:])
    typed = (folder / name.with_suffix('.typed')).read_bytes()
    baseline = (folder / name.with_suffix('.json')).read_bytes()
    header = json.loads(typed)
    expected = json.loads(baseline)
    projected = ['m0.1', *header[1:4], [method[:3] for method in header[4]]]
    if header[2] != owner or projected != expected:
        raise Rejected('tree_mismatch')
    program, report = translate(typed, src, rights, *inputs(job), 'lab-' + job)
    raw, dsl, folds = generate(exe, program)
    artifacts = folder / 'converted' / job
    artifacts.mkdir(parents=True, mode=0o700)
    for path, data in [('plugin.ir.json', raw), ('plugin.yaml', dsl)]:
        (artifacts / path).write_bytes(data)
    if runtime == 'wasm':
        module = wasm(exe, raw)
        (artifacts / 'plugin.wasm').write_bytes(module)
        report['wasm'] = sha256(module).hexdigest()
    report.update(
        folds=folds or [],
        ir=sha256(raw).hexdigest(),
        dsl=sha256(dsl).hexdigest(),
        source=rights['sha256'],
        typed=sha256(typed).hexdigest(),
        redistribution='HOLD',
    )
    (artifacts / 'analysis.json').write_text(json.dumps(report, sort_keys=True, indent=2) + '\n')
    return report


def exchanges(case):
    steps = []
    raw = fixture_url(case)
    u = urlsplit(raw)
    for entry in replay.exchanges(case):
        step = entry.copy()
        step['url'] = f'{u.scheme}://{u.netloc}' + step.pop('path')
        steps.append(step)
    return dict(steps=steps, clock_ms=replay.CLOCK * 1000)


def packet(case, dsl):
    job = case['job']
    method = json.loads(dsl)['manifest']['methods'][0]
    data = dict(
        follow=job == 'retry',
        name=case.get('filename'),
        size=case.get('size'),
        text={k: case[k] for k in replay.HOST_KEYS[:4] if case.get(k) is not None},
        numbers={'directsize': case['directsize']} if job == 'host' else {},
    )
    return dict(
        request=dict(api='1.0', method=method, url=fixture_url(case)),
        input=data,
        replay=exchanges(case),
        dsl=b64encode(dsl).decode(),
    )


def read_observation(raw, *, packaged=False):
    duplicate = False

    def fields(pairs):
        nonlocal duplicate
        data = dict(pairs)
        duplicate |= len(data) != len(pairs)
        if packaged:
            for key, value in pairs:
                if (
                    key == 'plan'
                    or (key == 'transfer_allowed' and value is not False)
                    or (key == 'replay' and value is not True)
                ):
                    raise Rejected('runtime_unsafe_result')
        return data

    def reject_number(_):
        raise ValueError('expected integer')

    value = json.loads(
        raw.decode('utf-8'), object_pairs_hook=fields, parse_constant=reject_number, parse_float=reject_number
    )
    if duplicate:
        raise ValueError('duplicate field')
    return value


def convert(job, obs):
    flags = {'follow', 'exclusive', 'cookie', 'available'}
    keys = flags | {'result', 'requests'}
    if job == 'host' and 'candidate' in obs:
        keys.add('candidate')
    if not isinstance(obs, dict) or obs.keys() != keys or any(type(obs[k]) is not bool for k in flags):
        raise ValueError('invalid observation')
    result = obs['result']
    allowed = {'api', 'status', 'retry_after_ms'} | {
        'host': {'url', 'metadata'},
        'crawl': {'links'},
        'retry': set(),
    }[job]
    if (
        not isinstance(result, dict)
        or result.keys() - allowed
        or result.get('api') != '1.0'
        or result.get('status') not in ('ok', 'not-found', 'temporary')
    ):
        raise ValueError('invalid result')
    out = dict(
        error=None if result['status'] == 'ok' else result['status'],
        retry_ms=result.get('retry_after_ms', 0 if result['status'] == 'temporary' else None),
        requests=obs['requests'],
    )
    if job == 'host':
        metadata = result['metadata']
        if not isinstance(metadata, dict) or metadata.keys() - {'name', 'size'}:
            raise ValueError('invalid metadata')
        out.update(
            normalized=result['url'],
            follow=obs['follow'],
            exclusive=obs['exclusive'],
            plan=None,
            metadata=dict(name=metadata.get('name'), size=metadata.get('size')),
        )
        if obs['available']:
            out['available'] = 'TRUE'
        if 'candidate' in obs:
            out['plan'] = dict(
                url=obs['candidate'],
                filename=metadata.get('name'),
                size=metadata.get('size'),
                transfer_allowed=False,
            )
    else:
        out['cookie'] = obs['cookie']
        if job == 'crawl':
            out.update(follow=obs['follow'], links=result.get('links', []))
    return out


FAULTS = {
    'different_cookie',
    'different_requests',
    'runtime_denied',
    'runtime_limit',
    'runtime_invalid',
    'runtime_unsupported',
    'runtime_unknown_version',
    'runtime_unavailable',
    'runtime_expired',
    'runtime_cancelled',
    'runtime_retry_unsafe',
    'runtime_intent_conflict',
    'runtime_unknown_operation',
    'runtime_needs_reconciliation',
    'runtime_timeout',
    'runtime_exit',
    'runtime_invalid_output',
    'runtime_unsafe_result',
    'not-started',
}


def differences(java, native):
    failures = differential.compare(java, native, metadata=True)
    for name, result in native.items():
        if name not in replay.CASES or not isinstance(result, dict) or result.keys() != {'fault'}:
            continue
        fault = result['fault']
        if fault in FAULTS and differential.complete(name, java.get(name), metadata=True):
            failures[name] = [fault.removeprefix('different_')]
    return failures


def compare(folder, exe, rejected, runtime):
    java = json.loads((folder / 'java-observed.json').read_bytes())
    if not isinstance(java, dict):
        raise Rejected('invalid_oracle')
    native, attempts = {}, {}
    for name, case in replay.CASES.items():
        job = case['job']
        if job in rejected:
            native[name] = None
            continue
        try:
            artifacts = folder / 'converted' / job
            dsl = (artifacts / 'plugin.yaml').read_bytes()
            data = packet(case, dsl)
            hashes = dict(dsl=sha256(dsl).hexdigest())
            if runtime == 'wasm':
                module = (artifacts / 'plugin.wasm').read_bytes()
                del data['dsl']
                data['wasm'] = b64encode(module).decode()
                hashes['wasm'] = sha256(module).hexdigest()
        except OSError:
            continue
        attempts[name] = hashes
        try:
            result = convert(job, read_observation(invoke(exe, data)))
            if not differential.complete(name, result, metadata=True):
                raise ValueError('invalid observation')
            native[name] = result
        except OSError:
            native[name] = dict(fault='not-started')
        except subprocess.TimeoutExpired:
            native[name] = dict(fault='runtime_timeout')
        except subprocess.SubprocessError:
            native[name] = dict(fault='runtime_exit')
        except Rejected as error:
            if error.reason in FAULTS:
                native[name] = dict(fault=error.reason)
            elif error.reason.startswith('load_') or error.reason in ('unsupported', 'limit', 'invalid'):
                native[name] = None
            else:
                native[name] = dict(fault='runtime_exit')
        except (KeyError, TypeError, ValueError, RecursionError):
            native[name] = dict(fault='runtime_invalid_output')
    (folder / 'attempts.json').write_text(json.dumps(attempts, sort_keys=True, indent=2) + '\n')
    failures = differences(java, native)
    (folder / 'observed.json').write_text(json.dumps(native, sort_keys=True, indent=2) + '\n')
    if failures:
        return failures, {}
    differential.check_examples(native)
    changed = dict(native)
    changed['redirect'] = dict(native['redirect'], links=[])
    changed['metadata'] = dict(native['metadata'], plan={})
    changed.pop('missing')
    negative = differential.compare(java, changed, metadata=True)
    if negative != {'redirect': ['links'], 'metadata': ['unsupported'], 'missing': ['not-run']}:
        raise Rejected('bad_negative_control')
    return {}, negative


def failure(folder):
    path = folder / 'translation-error'
    if path.is_symlink() or not path.is_file() or path.stat().st_size > 1024:
        return {}
    lines = path.read_bytes().splitlines()
    if len(lines) != 2:
        return {}
    target, message = lines
    for owner, (job, _) in ENTRIES.items():
        if target == '/'.join(owner.split('.')[-2:]).encode():
            error = diagnose(message)
            return {} if error.reason == 'manual_review' else {job: str(error)}
    return {}


def case_status(diff):
    if diff in (['not-run'], ['not-started']):
        return 'not-run'
    if diff == ['unsupported']:
        return 'unsupported'
    return 'different' if diff else 'equal'


def record(folder, reports, rejected, failures, negative, runtime):
    methods = [m for r in reports for m in r['methods']]
    counts = dict(equal=0, different=0, unsupported=0, **{'not-run': 0})
    outcomes = {}
    for name in replay.CASES:
        state = case_status(failures.get(name))
        counts[state] += 1
        outcomes[name] = state
    summary = dict(
        runtime=runtime,
        targets=dict(
            classes=len(ENTRIES), methods=sum(len(v[1]) for v in ENTRIES.values()), cases=len(outcomes)
        ),
        classes=len(reports),
        methods=len(methods),
        branches=sum(len(r['branches']) for r in reports),
        symbols=sum(len(m['dependencies']) for m in methods),
        folds=sum(len(r['folds']) for r in reports),
        rejected=rejected,
        cases=sorted(name for name, state in outcomes.items() if state == 'equal'),
        outcomes=outcomes,
        counts=counts,
        failures=failures,
        negative=negative,
        seed=replay.SEED,
        epoch=replay.CLOCK,
    )
    with (folder / 'summary.json').open('x') as file:
        json.dump(summary, file, sort_keys=True, indent=2)
        file.write('\n')
    print(json.dumps(summary, sort_keys=True))
    if failures or rejected:
        raise Rejected('incomplete_comparison')


def run(cache, ledger, folder, runtime='dsl'):
    os.umask(0o077)
    if (
        cache.is_relative_to(ROOT)
        or ROOT.is_relative_to(cache)
        or folder.parent != cache
        or folder.exists()
        or cache.stat().st_mode & 0o077
    ):
        raise ValueError('private fresh folder required')
    experiment(cache, sources(cache, ledger), folder, runtime)


def experiment(cache, rows, folder, runtime='dsl'):
    if runtime not in ('dsl', 'wasm'):
        raise Rejected('unsupported_runtime')
    reports, rejected = [], {}
    try:
        launch(cache, 'diff', folder)
        with TemporaryDirectory() as tmp:
            compiler, observer = build(Path(tmp))
            for owner, rights in rows.items():
                try:
                    reports.append(lower(cache, folder, owner, rights, compiler, runtime))
                except Rejected as error:
                    if error.reason in {
                        'tree_mismatch',
                        'source_mismatch',
                        'manifest_mismatch',
                        'invalid_tree',
                        'nondeterministic',
                    }:
                        raise
                    if error.reason == 'backend_failure':
                        continue
                    rejected[ENTRIES[owner][0]] = str(error)
            failures, negative = compare(folder, observer, rejected, runtime)
    except ValueError:
        # A failed input, image or oracle pin is not a translation result.
        raise Rejected('experiment_integrity') from None
    except (OSError, RuntimeError, subprocess.SubprocessError):
        if not folder.exists():
            folder.mkdir(mode=0o700)
        if not folder.is_dir() or folder.is_symlink():
            raise Rejected('lab_unavailable') from None
        rejected.update(failure(folder))
        failures = {
            name: ['unsupported' if case['job'] in rejected else 'not-run']
            for name, case in replay.CASES.items()
        }
        negative = {}
    record(folder, reports, rejected, failures, negative, runtime)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('cache', type=Path)
    parser.add_argument('ledger', type=Path)
    parser.add_argument('output', type=Path)
    parser.add_argument('--runtime', choices=('dsl', 'wasm'), default='dsl')
    args = parser.parse_args()
    try:
        run(args.cache.resolve(), args.ledger.absolute(), args.output.resolve(), args.runtime)
    except Rejected as error:
        sys.exit(str(error))
