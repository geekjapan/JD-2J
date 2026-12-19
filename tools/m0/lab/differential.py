import json
from hashlib import sha256
from pathlib import Path

from evaluate import Runtime, programs
from guard import verify
from replay import CASES, CLOCK, REDIRECT, SEED, observe

FIELDS = {
    'host': {'plan', 'normalized', 'exclusive', 'follow'},
    'crawl': {'cookie', 'follow', 'links'},
    'retry': {'cookie'},
}


def complete(name, row, *, metadata=False):
    if not isinstance(row, dict):
        return False
    fields = FIELDS[CASES[name]['job']] | {'requests', 'error', 'retry_ms'}
    if 'plan' in fields:
        if 'available' in row:
            fields.add('available')
        if metadata:
            fields.add('metadata')
            data = row.get('metadata')
            if not isinstance(data, dict) or data.keys() != {'name', 'size'}:
                return False
            if data['name'] is not None and not isinstance(data['name'], str):
                return False
            if data['size'] is not None and type(data['size']) is not int:
                return False
    if row.keys() != fields or not isinstance(row['requests'], list):
        return False
    if row['error'] not in (None, 'not-found', 'temporary'):
        return False
    if row['retry_ms'] is not None and (type(row['retry_ms']) is not int or row['retry_ms'] < 0):
        return False
    if any(type(row[k]) is not bool for k in ('follow', 'exclusive', 'cookie') if k in row):
        return False
    if 'links' in row and (
        not isinstance(row['links'], list) or not all(isinstance(v, str) and v for v in row['links'])
    ):
        return False
    if 'normalized' in row and not isinstance(row['normalized'], str):
        return False
    if 'available' in row and row['available'] != 'TRUE':
        return False
    for event in row['requests']:
        if (
            not isinstance(event, list)
            or len(event) != 3
            or event[0] != 'GET'
            or not isinstance(event[1], str)
            or type(event[2]) is not bool
        ):
            return False
    if row.get('plan') is not None:
        plan = row['plan']
        return (
            isinstance(plan, dict)
            and plan.keys() == {'url', 'filename', 'size', 'transfer_allowed'}
            and isinstance(plan['url'], str)
            and (plan['filename'] is None or isinstance(plan['filename'], str))
            and (plan['size'] is None or type(plan['size']) is int)
            and plan['transfer_allowed'] is False
        )
    return True


def compare(left, right, *, metadata=False):
    failures = {}
    if (left.keys() | right.keys()) - CASES.keys():
        failures['extra'] = ['unsupported']
    for name in CASES:
        if name not in left or name not in right:
            failures[name] = ['not-run']
            continue
        a, b = left[name], right[name]
        if not complete(name, a, metadata=metadata) or not complete(name, b, metadata=metadata):
            failures[name] = ['unsupported']
            continue
        different = sorted(k for k in a.keys() | b.keys() if k not in a or k not in b or a[k] != b[k])
        if different:
            failures[name] = different
    return failures


def check_examples(results):
    for name, result in results.items():
        retry = name == 'rate-limit'
        missing = name in ('missing', 'not-found', 'missing-location')
        expected = 'temporary' if retry else ('not-found' if missing else None)
        if result['error'] != expected or result['retry_ms'] != (3600000 if retry else None):
            raise ValueError('unexpected exception or delay')
        if result.get('cookie', True) is not True:
            raise ValueError('missing fixture cookie')
    if results['redirect']['links'] != [REDIRECT] or results['redirect']['follow']:
        raise ValueError('unexpected redirect handling')
    for name in ('missing-location', 'not-found'):
        if results[name]['links'] or results[name]['follow']:
            raise ValueError('unexpected links after error')
    for name in ('metadata', 'existing'):
        plan, case = results[name]['plan'], CASES[name]
        if (
            plan['size'] != case.get('size', case['directsize'])
            or plan['filename'] != case.get('filename', case['directname'])
            or not plan['url'].startswith('https://')
            or results[name]['available'] != 'TRUE'
        ):
            raise ValueError('unexpected plan')


def main():
    verify()
    output = Path('/out')
    hashes = json.loads(Path('/expected.json').read_bytes())['hashes']
    java_bytes = (output / 'java.json').read_bytes()
    java = json.loads(java_bytes)
    compiled = programs(output, hashes)
    native = observe(lambda case, server: Runtime(case, server.server_port).run(compiled[case['job']]))
    native_bytes = (json.dumps(native, sort_keys=True, indent=2) + '\n').encode()
    (output / 'native.json').write_bytes(native_bytes)
    failures = compare(java, native)
    if failures:
        raise RuntimeError(failures)
    check_examples(java)
    for name, data in (('java.json', java_bytes), ('native.json', native_bytes)):
        if sha256(data).hexdigest() != hashes[name]:
            raise RuntimeError(f'{name} differs from pinned observations')
    changed = dict(native)
    changed['redirect'] = dict(native['redirect'], links=['https://example.invalid/changed'])
    changed['metadata'] = dict(native['metadata'], plan=dict(native['metadata']['plan'], size=0))
    changed['rate-limit'] = dict(native['rate-limit'], retry_ms=0)
    changed['after-redirect'] = dict(requests=[])
    del changed['missing']
    negative = compare(java, changed)
    if negative != {
        'redirect': ['links'],
        'metadata': ['plan'],
        'missing': ['not-run'],
        'rate-limit': ['retry_ms'],
        'after-redirect': ['unsupported'],
    }:
        raise RuntimeError('negative control failed')
    summary = dict(equal=sorted(CASES), negative_control=negative, fixture_epoch=CLOCK, seed=SEED)
    (output / 'comparison.json').write_text(json.dumps(summary, sort_keys=True, indent=2) + '\n')


if __name__ == '__main__':
    main()
