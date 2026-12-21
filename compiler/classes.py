"""Class-level evidence. A single method observation never proves a class contract."""

from collections import Counter
from hashlib import sha256
import json
import re

from compiler import entries
from compiler.lower import Rejected

URL = 'https://files.example/item/coral'
GOOD = 'name=ocean.bin;path=../data/a;alt=../data/b;'
SECOND = 'name=reef.bin;path=../data/b;alt=../data/a;'
CASES = {
    'hoster': {
        'ready': [(200, GOOD), (200, GOOD)],
        'changed': [(200, SECOND), (200, SECOND)],
        'missing': [(404, GOOD)],
        'bad-meta': [(200, 'name=bad;')],
        'gone': [(200, GOOD), (410, GOOD)],
        'bad-plan': [(200, GOOD), (200, 'name=ocean.bin;')],
    },
    'crawler': {
        'ready': [(200, GOOD)],
        'changed': [(200, SECOND)],
        'missing': [(404, GOOD)],
        'bad-link': [(200, 'path=../data/a;alt=bad;')],
    },
}


# Success, changed content, and each applicable failure boundary, in invocation order.
CONTRACT = {
    'hoster': {
        'ready': ('', ''), 'changed': ('', ''), 'missing': ('unavailable',), 'bad-meta': ('invalid',),
        'gone': ('', 'unavailable'), 'bad-plan': ('', 'invalid'),
    },
    'crawler': {
        'ready': ('',), 'changed': ('',), 'missing': ('unavailable',), 'bad-link': ('invalid',),
    },
}
METHODS = {'hoster': ('fetch_metadata', 'prepare_download'), 'crawler': ('crawl_links',)}


def digest(value):
    return sha256(json.dumps(value, sort_keys=True, separators=(',', ':'), allow_nan=False).encode()).hexdigest()


def expected_result(method, name):
    filename, first, second = ('reef.bin', 'b', 'a') if name == 'changed' else ('ocean.bin', 'a', 'b')
    origin = 'https://files.example/data/'
    if method == 'fetch_metadata':
        return dict(api='1.0', metadata=dict(name=filename, size=4096))
    if method == 'crawl_links':
        return dict(api='1.0', links=[origin + first, origin + second])
    return dict(api='1.0', plan=dict(
        api='1.0', url=origin + first, method='GET', name=filename, expires_ms=1735689660000,
        split=False, resume=False, connections=1, bytes_per_second=0, retryable=True, retries=1,
    ))


def compare(kind, runs, *, expected):
    """Bind exact inputs, outputs and builds to an independently retained receipt for each backend."""
    if kind not in CONTRACT or runs.keys() != {'java', 'dsl', 'wasm'}:
        raise Rejected('missing_runtime')
    cases = CONTRACT[kind]
    for runtime, report in runs.items():
        if (
            report['kind'] != kind or report['runtime'] != runtime or report['cases'].keys() != cases.keys()
            or not re.fullmatch('[0-9a-f]{64}', report['module'])
            or digest(report) != expected[runtime]
        ):
            raise Rejected('changed_class_receipt')
    reference = runs['java']['cases']
    for name, errors in cases.items():
        pages = [dict(Status=code, Body=text) for code, text in CASES[kind][name]]
        for runtime, report in runs.items():
            case = report['cases'][name]
            trace = case['trace']
            if digest(case['pages']) != digest(pages) or case['url'] != URL:
                raise Rejected('mixed_class_cases')
            if (
                not trace or len(trace) > len(errors)
                or (len(trace) < len(errors) and (runtime == 'java' or not trace[-1]['Error']))
                or any(call.keys() != {'Method', 'Error', 'Calls', 'Result'} for call in trace)
            ):
                raise Rejected('incomplete_trace')
        for method, error, call in zip(METHODS[kind], errors, reference[name]['trace']):
            want = dict(
                Method=method, Error=error, Calls=[dict(method='GET', url=URL, follow=False, session=False)],
                Result=None if error else expected_result(method, name),
            )
            if digest(call) != digest(want):
                raise Rejected('invalid_reference')
    for rt in ('dsl', 'wasm'):
        if runs[rt]['features'] != (['http', 'links'] if kind == 'crawler' else ['download', 'http', 'metadata']):
            return 'unsupported'
    if any(call['Error'] == 'unsupported' for rt in ('dsl', 'wasm')
           for case in runs[rt]['cases'].values() for call in case['trace']):
        return 'unsupported'
    if any(digest(runs[rt]['cases']) != digest(reference) for rt in ('dsl', 'wasm')):
        return 'different'
    return 'matched'


def surface(records, declarations):
    resolved = entries.resolve(records, declarations, all_receivers=True)
    result = {}
    for owner, row in resolved.items():
        requested = ['createNewBrowserInstance']
        if row['kind'] == 'HostPlugin':
            requested.append('correctDownloadLink')
        preparation = []
        for name in requested:
            methods = [m for m in row['other_methods']
                       if m['entry'] == name and m['contract'] == entries.SIGNATURES[name][0]]
            if len(methods) != 1:
                raise Rejected('incomplete_preparation')
            preparation.append(methods[0])
        source = records[owner]
        result[owner] = dict(
            slots=row['entries'], preparation=preparation,
            dependencies={k: source[k] for k in ('api_surface', 'parent_calls', 'unresolved')},
        )
    return result


def inventory(records, declarations, details, mapped, groups, snapshot, expected):
    """Bind the typed surface to the independently reviewed outcomes before attaching them."""
    effective = surface(records, declarations)
    evidence = digest([snapshot, effective, mapped, details, groups])
    if evidence != expected or effective.keys() != details.keys():
        raise Rejected('changed_class_inventory')
    totals = {kind: Counter() for kind in entries.SLOTS}
    for owner, record in details.items():
        kind = record['kind']
        audit = effective[owner]
        points = audit['slots']
        if tuple((p['entry'], p['contract']) for p in points) != entries.SLOTS[kind]:
            raise Rejected('incomplete_class')
        if owner in mapped['entries']:
            reviewed = mapped['entries'][owner]['entries']
            for raw, result in zip(points, reviewed, strict=True):
                if any(result[k] != value for k, value in raw.items() if k != 'status'):
                    raise Rejected('mixed_declaration')
            points = audit['slots'] = reviewed
        refused = [p['reason'] for p in points if p['status'] == 'refused']
        generated = sum(p['status'] == 'generated' for p in points)
        if (len(refused), generated) != (record['entry_refused'], record['entry_generated']):
            raise Rejected('inconsistent_entries')
        status = (
            'rights-hold' if record['rights'] == 'rights-hold'
            else 'unsupported' if set(refused) - {'unreviewed_pattern'}
            else 'review-needed' if refused
            else 'incomplete' if record['inputs']
            else 'not-run'
        )
        # Existing studies measure isolated methods, never a complete class execution.
        record['class_audit'] = dict(
            audit, status=status, scenarios=0,
            missing=['preparation', 'runtime-dependencies', 'entry-sequence', 'success', 'failure'],
        )
        totals[kind].update([status])
        totals[kind].update(
            candidates=1, slots=len(points), preparation=len(audit['preparation']),
            feature_tested=int(record['inputs'] > 0), generated=generated, refused=len(refused),
            parent=sum(p['status'] == 'parent' for p in points),
            framework=sum(p['status'] == 'framework' for p in points),
            java_unmeasured=1,
        )
    return dict(sha256=evidence, kinds=totals, matched=0, java_required=0, java_free=0)
