"""Compare the five reviewed methods privately. No snapshots or translations go to stdout."""

import argparse
from base64 import b64encode
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import sys
from tempfile import TemporaryDirectory
from urllib.parse import urlsplit

from compiler.driver import ROOT, build, generate, invoke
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


def lower(cache, folder, owner, rights, exe):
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
    report.update(
        folds=folds or [],
        ir=sha256(raw).hexdigest(),
        dsl=sha256(dsl).hexdigest(),
        source=rights['sha256'],
        redistribution='HOLD',
    )
    (artifacts / 'analysis.json').write_text(json.dumps(report, sort_keys=True, indent=2) + '\n')
    return report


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
    steps = []
    raw = fixture_url(case)
    u = urlsplit(raw)
    for entry in replay.exchanges(case):
        step = entry.copy()
        step['url'] = f'{u.scheme}://{u.netloc}' + step.pop('path')
        steps.append(step)
    return dict(
        request=dict(api='1.0', method=method, url=raw),
        input=data,
        replay=dict(steps=steps, clock_ms=replay.CLOCK * 1000),
        dsl=b64encode(dsl).decode(),
    )


def convert(job, obs):
    result = obs['result']
    if result.get('plan') is not None or result['status'] not in ('ok', 'not-found', 'temporary'):
        raise ValueError('invalid observation')
    out = dict(
        error=None if result['status'] == 'ok' else result['status'],
        retry_ms=result.get('retry_after_ms'),
        requests=obs['requests'],
    )
    if job == 'host':
        out.update(normalized=result['url'], follow=obs['follow'], exclusive=obs['exclusive'], plan=None)
        if obs['available']:
            out['available'] = 'TRUE'
        if 'candidate' in obs:
            metadata = result['metadata']
            out['plan'] = dict(
                url=obs['candidate'], filename=metadata['name'], size=metadata['size'], transfer_allowed=False
            )
    else:
        out['cookie'] = obs['cookie']
        if job == 'crawl':
            out.update(follow=obs['follow'], links=result.get('links', []))
    return out


def compare(folder, exe):
    java = json.loads((folder / 'java.json').read_bytes())
    native = {}
    for name, case in replay.CASES.items():
        job = case['job']
        data = packet(case, (folder / 'converted' / job / 'plugin.yaml').read_bytes())
        native[name] = convert(job, json.loads(invoke(exe, data)))
    failures = differential.compare(java, native)
    if failures:
        raise ValueError(failures)
    differential.check_examples(native)
    changed = dict(native)
    changed['redirect'] = dict(native['redirect'], links=[])
    changed['metadata'] = dict(native['metadata'], plan={})
    changed.pop('missing')
    negative = differential.compare(java, changed)
    if negative != {'redirect': ['links'], 'metadata': ['unsupported'], 'missing': ['not-run']}:
        raise ValueError('bad negative control')
    (folder / 'observed.json').write_text(json.dumps(native, sort_keys=True, indent=2) + '\n')
    return dict(cases=sorted(native), negative=negative, seed=replay.SEED, epoch=replay.CLOCK)


def run(cache, ledger, folder):
    os.umask(0o077)
    if cache.is_relative_to(ROOT) or folder.parent != cache or folder.exists() or cache.stat().st_mode & 0o077:
        raise ValueError('private fresh folder required')
    rows = sources(cache, ledger)
    launch(cache, 'diff', folder)
    with TemporaryDirectory() as tmp:
        compiler, observer = build(Path(tmp))
        reports = [lower(cache, folder, owner, rights, compiler) for owner, rights in rows.items()]
        summary = compare(folder, observer)
    methods = [m for r in reports for m in r['methods']]
    summary.update(
        classes=len(reports),
        methods=len(methods),
        branches=sum(len(r['branches']) for r in reports),
        symbols=sum(len(m['dependencies']) for m in methods),
        folds=sum(len(r['folds']) for r in reports),
    )
    (folder / 'summary.json').write_text(json.dumps(summary, sort_keys=True, indent=2) + '\n')
    print(json.dumps(summary, sort_keys=True))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('cache', type=Path)
    parser.add_argument('ledger', type=Path)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    run(args.cache.resolve(), args.ledger.absolute(), args.output.resolve())
