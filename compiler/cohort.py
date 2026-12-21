"""Compare a separately reviewed private feature set. Report only aggregate counts."""

import argparse
from base64 import b64encode
from collections import Counter
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory
from urllib.parse import urlsplit

from compiler import batch, coverage, dashboard, driver, feature, lab, survey
from compiler.lower import Rejected
from tools.m0.lab import features
from tools.m0.mirror import files
from tools.m0.run_lab import launch

IDENTIFIERS = 'L2-identifiers'
EXTENDED_IDENTIFIERS = ('L3-identifiers', 'L4-identifiers')
CRAWLER_STATUS = 'crawler-status'
END_ANCHORS = 'end-anchors'
RESUME_POLICY = 'resume-policy'
CHUNK_POLICY = 'chunk-policy'
INHERITED = 'inherited-capture'
POLICIES = {
    RESUME_POLICY: (feature.RESUME, 'resume', ('L2', 'L4')),
    CHUNK_POLICY: (feature.CHUNKS, 'chunks', ('L2', 'L3', 'L4')),
}
DEFERRED = {*POLICIES, INHERITED}
STATUS_CODES = (200, 403, 404, 410, 502)


def study_key(level, prior_l2):
    if prior_l2 is not None:
        if level != 'L2':
            raise Rejected('unapproved_study')
        return IDENTIFIERS
    if level in ('L1', 'L2', CRAWLER_STATUS, END_ANCHORS) or level in DEFERRED:
        return level
    key = f'{level}-identifiers'
    if key not in EXTENDED_IDENTIFIERS:
        raise Rejected('unapproved_study')
    return key


def reviewed(cache, path, key):
    coverage.private_input(cache, path)
    digest = batch.read(batch.DATA / 'studies.json')[key]
    if path.stat().st_size > 2**20 or path.parent != cache:
        raise Rejected('invalid_review')
    raw = path.read_bytes()
    if sha256(raw).hexdigest() != digest:
        raise Rejected('changed_review')
    return digest, lab.read_observation(raw)


def anchored_identifier(item):
    return item['entry'] == 'getFID' and any(feature.end_anchored(p) for p, _ in item['patterns'])


def assigned(key, row, item):
    entry = item['entry']
    if key == INHERITED:
        decl = item.get('declaration')
        return (
            entry == feature.CAPTURE and row['kind'] == 'DecrypterPlugin' and item['kind'] == 'crawler'
            and isinstance(decl, dict) and decl.keys() == {'owner', 'entry', 'signature', 'position', 'sha256'}
            and row['domains'] and not row['unresolved']
            and row['parents'] and row['parents'][0] == decl['owner'] and item['owner'] != decl['owner']
            and re.fullmatch(r'jd\.plugins\.decrypter\.[A-Za-z_]\w{0,190}', decl['owner'], re.ASCII)
            and re.fullmatch(r'[A-Za-z_]\w{0,190}', decl['entry'], re.ASCII)
            and re.fullmatch(r'[1-9]\d*:[1-9]\d*', decl['position'], re.ASCII)
            and decl['signature'] == feature.SIGNALS[entry][0]
            and item['registered'] is None and item['origins'] == ['https://fixture.invalid']
            and len(item['patterns']) == 1 and item['patterns'][0][1] == 34
            and len(item['cases']) == 5 and all(c['page'] and c['page']['code'] == 200 for c in item['cases'])
        )
    if entry == feature.CAPTURE or 'declaration' in item:
        return False
    if key in POLICIES:
        expected, path, levels = POLICIES[key]
        return (
            entry == expected and row['level'] in levels
            and row['kind'] == 'HostPlugin' and item['kind'] == 'hoster'
            and item['origins'] == ['https://fixture.invalid']
            and item['registered'] is None and item['patterns'] == []
            and item['cases'] == [
                dict(url='https://fixture.invalid/' + path, args=[mode], page=None) for mode in feature.ACCOUNT_MODES
            ]
        )
    if entry in feature.POLICY_RESULTS or anchored_identifier(item) != (key == END_ANCHORS):
        return False
    if key == CRAWLER_STATUS:
        return row['kind'] == 'DecrypterPlugin' and row['level'] in ('L1', 'L2', 'L4') and entry == 'isOffline'
    if key == END_ANCHORS:
        return row['kind'] == 'HostPlugin' and row['level'] in ('L2', 'L3', 'L4') and entry == 'getFID'
    return row['level'] == key.removesuffix('-identifiers') and (
        key == row['level'] or (row['kind'] == 'HostPlugin' and entry == 'getFID')
    )


def check_case_results(item, java, responses):
    if anchored_identifier(item) and [r['scalar']['kind'] for r in java] != ['text', 'text', 'null', 'null']:
        raise Rejected('invalid_anchor_cases')
    entry = item['entry']
    if entry == feature.CAPTURE and (
        [r['scalar']['kind'] for r in java] != ['text', 'text', 'text', 'null', 'null']
        or len({r['scalar']['value'] for r in java[:3]}) != 3
    ):
        raise Rejected('invalid_capture_cases')
    if entry in feature.POLICY_RESULTS and (
        len(java) != len(feature.ACCOUNT_MODES) or responses != [[] for _ in java]
        or any(not valid_reference(entry, r) or r['requests'] != [] for r in java)
        or len({r['scalar']['value'] for r in java}) < 2
    ):
        raise Rejected('invalid_resume_cases' if entry == feature.RESUME else 'invalid_chunk_cases')


def license_for(rights, target):
    path = 'src/' + target['owner'].replace('.', '/') + '.java'
    proof = rights.get(path)
    if (
        not proof or proof['sha256'] != target['sha256']
        or proof['revision'] != 54386
        or proof['review']['translation'] != 'HOLD'
        or proof['redistribution'] != 'HOLD'
        or proof['markers'] != ['GPL-3.0-or-later']
        or not proof['claims']
    ):
        raise Rejected('license_restriction')
    return path, proof


def check_scope(study, records, rights, level, *, prior_l2=None):
    key = study_key(level, prior_l2)
    if (
        study.keys() != {'schema', 'revision', 'purpose', 'redistribution', 'entries'}
        or study['schema'] != 'comparison/1'
        or study['revision'] != 54386
        or study['purpose'] != 'isolated-methods'
        or study['redistribution'] != 'HOLD'
    ):
        raise Rejected('unapproved_study')
    checked = {}
    for item in study['entries']:
        extra = {'declaration'} if key == INHERITED else set()
        if item.keys() != extra | {
            'owner', 'entry', 'kind', 'sha256', 'approval', 'origins', 'registered', 'patterns', 'cases'
        }:
            raise Rejected('unapproved_feature')
        owner, entry = item['owner'], item['entry']
        row = records.get(owner)
        if (
            not row
            or owner in checked
            or (prior_l2 is not None and owner in prior_l2)
            or not assigned(key, row, item)
            or row['scope']
            or row['rights']['decision'] != 'needs-method-review'
            or item['sha256'] != row['source']['sha256']
            or item['approval'] != 'local-only'
            or not re.fullmatch(r'jd\.plugins\.(hoster|decrypter)\.[A-Za-z_]\w{0,190}', owner, re.ASCII)
            or entry not in feature.SIGNALS
        ):
            raise Rejected('unapproved_feature')
        path, proof = license_for(rights, item)
        if key == INHERITED:
            path, proof = license_for(rights, item['declaration'])
        kind = {'HostPlugin': 'hoster', 'DecrypterPlugin': 'crawler'}[row['kind']]
        if (
            item['kind'] != kind
            or not 2 <= len(item['cases']) <= 12
            or (owner.startswith('jd.plugins.hoster.')) != (kind == 'hoster')
            or (entry in ('decryptIt', 'getFileTitle', 'isOffline', 'isSelfhosted', feature.CAPTURE)) != (kind == 'crawler')
        ):
            raise Rejected('invalid_cases')
        if len({json.dumps(c, sort_keys=True) for c in item['cases']}) != len(item['cases']):
            raise Rejected('duplicate_case')
        for case in item['cases']:
            validate_case(item, case, status_probe=key == CRAWLER_STATUS)
        if key == END_ANCHORS:
            urls = [case['url'] for case in item['cases']]
            if (
                item['registered'] is not None
                or len(urls) != 4
                or any(' ' in url for url in urls)
                or not urls[2].startswith(tuple(urls[:2]))
            ):
                raise Rejected('invalid_cases')
        if key == CRAWLER_STATUS and (
            item['origins'] != ['https://fixture.invalid']
            or item['patterns'] != []
            or item['registered'] is not None
            or len({case['page']['body'] for case in item['cases']}) != 1
            or tuple(case['page']['code'] for case in item['cases']) != STATUS_CODES
        ):
            raise Rejected('invalid_cases')
        checked[owner] = dict(
            repository='jdownloader/trunk',
            revision='r54386',
            file=path,
            sha256=proof['sha256'],
            license=proof['markers'][0],
            copyright=' '.join(proof['claims']),
        )
    names = {item['entry'] for item in study['entries']}
    if level == 'L1' and (
        Counter(item['kind'] for item in study['entries']) != {'hoster': 5, 'crawler': 5}
        or not feature.PAGE.intersection(names)
        or not names.intersection({'getFID', 'getURLTitle', 'getFileTitle'})
        or 'decryptIt' not in names
    ):
        raise Rejected('incomplete_cohort')
    if not checked:
        raise Rejected('empty_cohort')
    return checked


def validate_case(item, case, *, status_probe=False):
    raw = case['url']
    entry = item['entry']
    if item['patterns'] and any(
        x is not None and (not x.isascii() or not x.isprintable()) for x in case['args']
    ):
        raise Rejected('semantic_mismatch')
    uri = urlsplit(raw)
    expected = sum(1 for role in feature.SIGNALS[entry][1] if role.startswith('arg'))
    if (
        case.keys() != {'url', 'args', 'page'}
        or not isinstance(case['args'], list)
        or len(case['args']) != expected
        or any(x is not None and (not isinstance(x, str) or len(x) > 2048) for x in case['args'])
        or not raw.isascii()
        or len(raw) > 2048
        or not raw.isprintable()
        or uri.scheme not in ('http', 'https')
        or not uri.hostname
        or uri.username is not None
        or uri.fragment
        or uri.query
        or f'{uri.scheme}://{uri.netloc.lower()}' not in item['origins']
        or (case['page'] is not None) != (entry in feature.PAGE)
    ):
        raise Rejected('invalid_case')
    if case['page'] is not None:
        p = case['page']
        if (
            raw != 'https://fixture.invalid/page'
            or p.keys() != {'body', 'code'}
            or type(p['code']) is not int
            or p['code'] not in (STATUS_CODES if status_probe and entry == 'isOffline' else (200, 404))
            or not 0 < len(p['body'].encode()) <= 65536
            or not p['body'].isascii()
            or not p['body'].isprintable()
        ):
            raise Rejected('invalid_page')


def restore(case, responses):
    if case['page'] is None:
        if responses != []:
            raise Rejected('unexpected_exchange')
        return []
    page = case['page']
    expected = [dict(code=page['code'], sha256=sha256(page['body'].encode()).hexdigest())]
    if not same(dict(steps=expected), dict(steps=responses)):
        raise Rejected('changed_response')
    return [dict(url=case['url'], code=responses[0]['code'], body=page['body'])]


def packet(program, case, steps):
    method = program['manifest']['methods'][0]
    text = {f'arg{i}': arg for i, arg in enumerate(case['args']) if arg is not None}
    return dict(
        request=dict(api='1.0', method=method, url=case['url']),
        input=dict(text=text),
        replay=dict(clock_ms=lab.replay.CLOCK * 1000, steps=steps),
    )


def projection(entry, case, reply):
    scalar = reply.pop('scalar', None)
    core = reply.pop('result')
    observed = dict(requests=reply.pop('requests'))
    flags = dict(follow=False, exclusive=False, cookie=False, available=False)
    if scalar is not None:
        if (
            scalar.keys() != {'kind', 'value'}
            or scalar['kind'] not in ('text', 'bool', 'i32', 'null', 'defect', 'null-receiver')
            or not isinstance(scalar['value'], str)
        ):
            raise Rejected('invalid_scalar')
        observed['scalar'] = scalar
    expected = dict(api='1.0', status='ok')
    if entry == 'requestFileInformation':
        expected.update(url=case['url'], metadata={})
        for flag in ('available', 'follow', 'exclusive'):
            observed[flag] = flags[flag] = reply[flag]
    if entry == 'decryptIt' and scalar is None:
        observed['links'] = core.pop('links', [])
    if 'plan' in core or 'candidate' in reply:
        raise Rejected('runtime_unsafe_result')
    if (
        reply.keys() != flags.keys()
        or any(type(v) is not bool for v in reply.values())
        or not isinstance(core.get('api'), str)
        or not isinstance(core.get('status'), str)
        or not isinstance(observed['requests'], list)
        or core.keys() - {'api', 'status', 'metadata', 'links', 'url', 'matched', 'methods', 'retry_after_ms'}
    ):
        raise ValueError('invalid observation')
    if core != expected or reply != flags:
        raise Rejected('different_output')
    if not valid_reference(entry, observed):
        raise Rejected('invalid_scalar')
    return observed


def same(expected, actual):
    if not isinstance(expected, dict) or not isinstance(actual, dict):
        return False
    return json.dumps(expected, sort_keys=True) == json.dumps(actual, sort_keys=True)


def valid_reference(entry, record):
    if not isinstance(record, dict):
        return False
    if entry == 'requestFileInformation':
        flags = {'available', 'exclusive', 'follow'}
        return record.keys() == flags | {'requests'} and all(type(record[k]) is bool for k in flags)
    if entry == 'decryptIt':
        if 'links' in record:
            links = record['links']
            return (
                record.keys() == {'requests', 'links'}
                and isinstance(links, list)
                and all(isinstance(link, str) for link in links)
            )
        return record.keys() == {'requests', 'scalar'} and record['scalar'] == dict(kind='defect', value='')
    if record.keys() != {'requests', 'scalar'}:
        return False
    value = record['scalar']
    if entry == feature.CHUNKS:
        if not isinstance(value, dict) or value.keys() != {'kind', 'value'} or value['kind'] != 'i32':
            return False
        text = value['value']
        return (
            isinstance(text, str) and re.fullmatch(r'0|-?[1-9][0-9]{0,9}', text) is not None
            and -(1 << 31) <= int(text) < (1 << 31)
        )
    if entry == 'getFileTitle' and value == dict(kind='null-receiver', value=''):
        return True
    if entry in ('isSelfhosted', 'isOffline', feature.RESUME):
        return value in (dict(kind='bool', value='true'), dict(kind='bool', value='false'))
    return value == dict(kind='null', value='') or (
        value.keys() == {'kind', 'value'} and value['kind'] == 'text' and isinstance(value['value'], str)
    )


def checked_bytes(path, hashes):
    data = path.read_bytes()
    if hashes is not None and hashes.get(path.parent.name + '/' + path.name) != sha256(data).hexdigest():
        raise Rejected('changed_receipt')
    return data


def read_references(item, folder, hashes=None):
    java, responses, steps = [], [], []
    for i, case in enumerate(item['cases']):
        record = lab.read_observation(checked_bytes(folder / f'{i}.json', hashes))
        try:
            if record.pop('receipt', None) != features.receipt(item, case, record):
                raise Rejected('changed_reference')
            receipt = record.pop('responses', None)
            if not valid_reference(item['entry'], record):
                raise Rejected('invalid_reference')
            expected = [['GET', '/page', False]] if case['page'] else []
            if not same(dict(events=record['requests']), dict(events=expected)):
                raise Rejected('changed_request')
            steps.append(restore(case, receipt))
        except Rejected as fault:
            with (folder / 'invalid-reference.json').open('x') as out:
                json.dump(dict(case=i, reason=fault.reason), out)
            raise
        java.append(record)
        responses.append(receipt)
    check_case_results(item, java, responses)
    return java, responses, steps


def check_references(item, folder, result, hashes=None):
    java, responses, _ = read_references(item, folder, hashes)
    observed = dict(java=result.get('java'), responses=result.get('responses'))
    if not same(dict(java=java, responses=responses), observed):
        raise Rejected('changed_receipt')


def prepare(item, source, folder):
    if 'signature' in item and not item['cases']:
        if any(folder.glob('*.json')):
            raise Rejected('unexpected_reference')
        observed = [], [], []
    else:
        observed = read_references(item, folder)
    return *translation(item, source, folder), *observed


def translation(item, source, folder, hashes=None):
    original = source.read_bytes()
    if sha256(original).hexdigest() != item['source']['sha256']:
        raise Rejected('source_mismatch')
    refused, tree = folder / 'rejected', folder / 'method.typed'
    if refused.exists() == tree.exists():
        raise Rejected('invalid_translation_receipt')
    if refused.exists():
        data = checked_bytes(refused, hashes)
        if not features.DIAGNOSTIC.fullmatch(data):
            raise Rejected('invalid_translation_receipt')
        translation = driver.diagnose(data)
    else:
        translation = checked_bytes(tree, hashes)
    return original, translation


def observe(executable, message, entry, case, reference):
    try:
        reply = lab.read_observation(driver.invoke(executable, message, '-feature'), packaged=True)
        result = projection(entry, case, reply)
        if same(reference, result):
            return dict(status='equal', reason=None, result=result)
        return dict(status='different', reason='observation', result=result)
    except Rejected as fault:
        reason = fault.reason
        if reason == 'runtime_unsafe_result':
            raise
        if reason in ('different_requests', 'different_cookie', 'different_output'):
            return dict(status='different', reason=reason, result=None)
        if reason == 'invalid_scalar':
            reason = 'runtime_invalid_output'
        if reason not in lab.FAULTS and not reason.startswith('load_'):
            reason = 'runtime_exit'
    except OSError:
        return dict(status='not-run', reason='not-started', result=None)
    except subprocess.TimeoutExpired:
        reason = 'runtime_timeout'
    except subprocess.SubprocessError:
        reason = 'runtime_exit'
    except (KeyError, ValueError, AttributeError, TypeError, RecursionError):
        reason = 'runtime_invalid_output'
    return dict(status='execution-error', reason=reason, result=None)


def refusal_allowed(entry, reason):
    return reason in (
        'unsupported_syntax',
        'unsupported_api',
        'unsupported_control_flow',
        'unsupported_signature',
        'semantic_mismatch',
        'unresolved_dependency',
        'unreachable',
    ) or (entry in feature.POLICY_RESULTS and reason in ('unsupported', 'invalid', 'limit'))


def compile_method(item, original, typed, folder, tools):
    registered = item['registered']
    try:
        if isinstance(typed, Rejected):
            raise typed
        program, report = feature.translate(
            typed,
            original,
            item['source'],
            item['origins'],
            'method-check',
            item['entry'],
            item['kind'],
            map(tuple, item['patterns']),
            tuple(registered) if registered else None,
            item.get('declaration'),
        )
        raw, dsl, _ = driver.generate(tools[0], program)
        binaries = {'dsl': dsl, 'wasm': driver.wasm(tools[0], raw)}
    except Rejected as fault:
        if fault.reason == 'unsupported' and fault.position and item['patterns']:
            fault = Rejected('semantic_mismatch', fault.position)
        if not refusal_allowed(item['entry'], fault.reason):
            raise
        return dict(conversion='refused', reason=fault.reason, position=fault.position), None, None
    hashes = {}
    for name, value in dict(ir=raw, typed=typed, **binaries).items():
        hashes[name] = sha256(value).hexdigest()
        if name != 'typed':
            (folder / ('module.' + name)).write_bytes(value)
    return dict(conversion='generated', hashes=hashes, analysis=report), program, binaries


def not_run(n):
    return {rt: [dict(status='not-run') for _ in range(n)] for rt in batch.RUNTIMES}


def compare(item, prepared, folder, tools):
    original, typed, *observed = prepared
    compiled = compile_method(item, original, typed, folder, tools)
    return replay_method(item, compiled, observed, tools)


def replay_method(item, compiled, observed, tools):
    result, program, binaries = compiled
    java, responses, replay = observed
    if result['conversion'] == 'refused':
        return dict(result, java=java, responses=responses, variants=not_run(len(java)))
    results = {}
    for rt, artifact in binaries.items():
        outcomes = []
        for case, reference, reply_steps in zip(item['cases'], java, replay, strict=True):
            message = packet(program, case, reply_steps)
            message[rt] = b64encode(artifact).decode()
            outcomes.append(observe(tools[1], message, item['entry'], case, reference))
        results[rt] = outcomes
    return dict(result, java=java, responses=responses, variants=results)


def compare_policies(cache, study, entries, tools, temp, hashes):
    compiled = []
    for item, source, folder in entries:
        original, typed = translation(item, source, folder, hashes)
        if {p.name for p in folder.iterdir()} not in ({'rejected'}, {'method.typed'}):
            raise Rejected('unexpected_reference')
        ready = compile_method(item, original, typed, folder, tools)
        compiled.append(ready)
        for name, digest in ready[0].get('hashes', {}).items():
            if name != 'typed':
                hashes[f'{folder.name}/module.{name}'] = digest
    mask = ''.join('1' if result['conversion'] == 'generated' else '0' for result, _, _ in compiled)
    if '1' in mask:
        # The second lab gets the same pinned plan and only the indices with both binaries.
        destination = entries[0][2].parent
        refs = destination.with_name(destination.name + '-references')
        observed = launch(cache, 'features', refs, study=study, policy_mask=mask)
        coverage.private_input(cache, refs, tree=True)
        expected = {'guard.json'} | {str(i) for i, flag in enumerate(mask) if flag == '1'}
        guard = destination / 'guard.json'
        if (
            {f.name for f in refs.iterdir()} != expected
            or observed['guard.json'] != hashes['guard.json']
            or (refs / 'guard.json').read_bytes() != guard.read_bytes()
        ):
            raise Rejected('unexpected_reference')
        hashes.update(observed)
        for i, (item, _, folder) in enumerate(entries):
            if mask[i] == '0':
                continue
            records = refs / str(i)
            if {p.name for p in records.iterdir()} != {f'{j}.json' for j in range(len(item['cases']))}:
                raise Rejected('unexpected_reference')
            for p in records.iterdir():
                with (folder / p.name).open('xb') as out:
                    out.write(p.read_bytes())
        refs.rename(temp / 'references')
    outcomes = {}
    for (item, _, folder), ready in zip(entries, compiled, strict=True):
        if ready[0]['conversion'] == 'refused':
            result = dict(ready[0], reference='not-run', java=[], responses=[], variants=not_run(len(item['cases'])))
        else:
            result = replay_method(item, ready, read_references(item, folder, hashes), tools)
        outcomes[item['owner']] = result
    return outcomes


def finalize(study, outcomes):
    if len(outcomes) != len(study['entries']) or set(outcomes) != {
        item['owner'] for item in study['entries']
    }:
        raise Rejected('missing_outcome')
    totals = {rt: Counter() for rt in batch.RUNTIMES}
    verified = 0
    for item in study['entries']:
        record = outcomes[item['owner']]
        n = len(item['cases'])
        tests = record['variants']
        if tests.keys() != totals.keys():
            raise Rejected('missing_runtime')
        generated = record['conversion'] == 'generated'
        if not generated and (record['conversion'] != 'refused' or not record.get('reason')):
            raise Rejected('invalid_conversion')
        equal = generated
        if not generated and item['entry'] in (*feature.POLICY_RESULTS, feature.CAPTURE):
            pos = record.get('position')
            if (
                not refusal_allowed(item['entry'], record['reason'])
                or (pos is not None and (not isinstance(pos, str) or not re.fullmatch(r'[0-9]+:[0-9]+', pos)))
                or record.get('reference') != 'not-run'
                or n != (5 if item['entry'] == feature.CAPTURE else len(feature.ACCOUNT_MODES))
                or record.get('java') != [] or record.get('responses') != []
                or tests != not_run(n) or record.keys() != {
                    'conversion', 'reason', 'position', 'reference', 'java', 'responses', 'variants'
                }
            ):
                raise Rejected('invalid_refusal')
        else:
            if 'reference' in record:
                raise Rejected('invalid_refusal')
            if not n or len(record['java']) != n:
                raise Rejected('missing_reference')
            check_case_results(item, record['java'], record.get('responses'))
        for rt, cases in tests.items():
            if len(cases) != n:
                raise Rejected('missing_outcome')
            for i, trial in enumerate(cases):
                status = trial['status']
                if status == 'equal':
                    if not generated or not same(record['java'][i], trial['result']) or trial.get('reason'):
                        raise Rejected('invalid_success')
                elif status != 'not-run' and (
                    not generated or status not in ('different', 'execution-error') or not trial.get('reason')
                ):
                    raise Rejected('invalid_failure')
                totals[rt][status] += 1
                equal &= status == 'equal'
        verified += int(equal)
    return dict(classes=len(outcomes), verified=verified, variants=totals)


def policy_report(path, hashes):
    raw = (path / 'results.json').read_bytes()
    if sha256(raw).hexdigest() != hashes['results.json'] or files(path) != hashes:
        raise Rejected('changed_receipt')
    return json.loads(raw)


def run(
    cache, inventory, ledger, edges, comparison, study, digest, destination, level, *, prior_l2=None, receipts=None,
):
    os.umask(0o077)
    survey.private_output(cache, destination)
    expected, plan = reviewed(cache, study, study_key(level, prior_l2))
    if digest != expected:
        raise Rejected('unapproved_study')
    previous = None
    if prior_l2 is not None:
        _, prior = reviewed(cache, prior_l2, 'L2')
        previous = {item['owner'] for item in prior['entries']}
    records = survey.inspect(cache, inventory, ledger, edges, comparison)['records']
    proofs = batch.checked_rows(ledger, batch.read(batch.DATA / 'plugins.json')['sha256']['rights.jsonl'])
    rights = {r['path']: r for r in proofs if r['project'] == 'trunk'}
    approved = check_scope(plan, records, rights, level, prior_l2=previous)
    if batch.digest(study) != digest:
        raise Rejected('changed_review')
    hashes = launch(cache, 'features', destination, study=(study, digest))
    coverage.private_input(cache, destination, tree=True)
    entries = []
    for i, item in enumerate(plan['entries']):
        item = dict(item, source=approved[item['owner']])
        folder = destination / str(i)
        source = cache / 'full/trunk' / item['source']['file']
        entries.append((item, source, folder))
    with TemporaryDirectory(dir=cache) as directory:
        tools = driver.build(Path(directory))
        if level in DEFERRED:
            outcomes = compare_policies(cache, (study, digest), entries, tools, Path(directory), hashes)
        else:
            prepared = [(item, prepare(item, source, folder), folder) for item, source, folder in entries]
            outcomes = {item['owner']: compare(item, data, folder, tools) for item, data, folder in prepared}
    summary = finalize(plan, outcomes)
    report = dict(review=digest, results=outcomes, summary=summary)
    for name, data in (
        ('results.json', json.dumps(report, sort_keys=True).encode()),
        ('dashboard.html', dashboard.render(records, plan['entries'], outcomes).encode()),
    ):
        with (destination / name).open('xb') as out:
            out.write(data)
        if level in DEFERRED:
            hashes[name] = sha256(data).hexdigest()
    if level in DEFERRED:
        if files(destination) != hashes:
            raise Rejected('changed_receipt')
        if receipts is not None:
            receipts[level] = hashes
    if summary['verified'] != summary['classes']:
        raise Rejected('partial_comparison')
    return summary


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__, exit_on_error=False)
    for name in ('cache', 'inventory', 'ledger', 'edges', 'comparison', 'study', 'destination'):
        parser.add_argument(name, type=Path)
    parser.add_argument('--digest', required=True)
    parser.add_argument('--level', choices=['L1', 'L2'], default='L1')
    try:
        print(json.dumps(run(**vars(parser.parse_args())), sort_keys=True))
    except Rejected as error:
        sys.exit(error.reason)
    except (
        OSError,
        ValueError,
        LookupError,
        TypeError,
        AttributeError,
        RecursionError,
        subprocess.SubprocessError,
    ):
        sys.exit('comparison_failed')
