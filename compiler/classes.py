"""Class-level evidence. A single method observation never proves a class contract."""

from collections import Counter
from hashlib import sha256
import json
import re

from compiler import entries
from compiler.lower import Rejected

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
        case = reference[name]
        if len(case['trace']) != len(errors) or len(case['pages']) != len(errors):
            raise Rejected('incomplete_trace')
        for method, error, call in zip(METHODS[kind], errors, case['trace']):
            request = dict(method='GET', url=case['url'], follow=False, session=False)
            field = {'fetch_metadata': 'metadata', 'prepare_download': 'plan', 'crawl_links': 'links'}[method]
            result = call['Result']
            if (
                call['Method'] != method or call['Error'] != error or call['Calls'] != [request]
                or (result is not None if error else not result or not result.get(field))
            ):
                raise Rejected('invalid_reference')
    if reference['ready']['trace'] == reference['changed']['trace']:
        raise Rejected('unexercised_output')
    for runtime in ('dsl', 'wasm'):
        variant = runs[runtime]
        for name, case in variant['cases'].items():
            if case['pages'] != reference[name]['pages'] or case['url'] != reference[name]['url']:
                raise Rejected('mixed_class_cases')
    if any('java' in runs[rt]['dependencies'] for rt in ('dsl', 'wasm')):
        return 'java-required'
    for rt in ('dsl', 'wasm'):
        if runs[rt]['dependencies'] != (['http', 'links'] if kind == 'crawler' else ['download', 'http', 'metadata']):
            return 'unsupported'
    if any(call['Error'] == 'unsupported' for rt in ('dsl', 'wasm')
           for case in runs[rt]['cases'].values() for call in case['trace']):
        return 'unsupported'
    if any(digest(runs[rt]['cases']) != digest(reference) for rt in ('dsl', 'wasm')):
        return 'different'
    return 'matched'


def inventory(records, declarations, details, mapped, groups, snapshot, expected):
    """Build one private, pinned record of the effective slots and the replay used for each receiver."""
    resolved = entries.resolve(records, declarations, all_receivers=True)
    slots = {owner: row['entries'] for owner, row in resolved.items()}
    evidence = digest([snapshot, slots, mapped, details, groups])
    if evidence != expected or slots.keys() != details.keys():
        raise Rejected('changed_class_inventory')
    totals = {kind: Counter() for kind in entries.SLOTS}
    for owner, record in details.items():
        kind = record['kind']
        points = slots[owner]
        if tuple((p['entry'], p['contract']) for p in points) != entries.SLOTS[kind]:
            raise Rejected('incomplete_class')
        # Frozen studies have no class-level scenarios or direct proof of a mandatory Java runtime.
        status = (
            'rights-hold' if record['rights'] == 'rights-hold'
            else 'unsupported' if record['entry_refused']
            else 'incomplete' if record['inputs']
            else 'not-run'
        )
        record['class_audit'] = dict(status=status, slots=points, scenarios=0)
        totals[kind].update([status])
        totals[kind].update(
            candidates=1, slots=len(points), feature_tested=int(record['inputs'] > 0),
            generated=record['entry_generated'], refused=record['entry_refused'],
            parent=sum(p['status'] == 'parent' for p in points),
            framework=sum(p['status'] == 'framework' for p in points),
            java_unmeasured=1,
        )
    return dict(sha256=evidence, kinds=totals, matched=0, java_required=0, java_free=0)
