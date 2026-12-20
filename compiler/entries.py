"""Resolve the frozen L1 entry points. Convert only individually reviewed declarations."""

import argparse
from collections import Counter
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory

from compiler import batch, cohort, coverage, driver, lab, survey
from compiler.lower import Rejected, SIGNATURES
from tools.m0.report import rows
from tools.m0.run_lab import launch

SLOTS = {
    'HostPlugin': (
        ('requestFileInformation', SIGNATURES['requestFileInformation'][0]),
        ('handleFree', '(jd.plugins.DownloadLink)void'),
        ('handlePremium', '(jd.plugins.DownloadLink,jd.plugins.Account)void'),
    ),
    'DecrypterPlugin': (
        ('decryptIt', SIGNATURES['decryptIt'][0]),
        ('decryptIt', '(jd.controlling.linkcrawler.CrawledLink)java.util.ArrayList'),
    ),
}


def declarations(folder):
    if any(rows(folder / 'errors.tsv')):
        raise Rejected('incomplete_analysis')
    classes = {}
    for row in rows(folder / 'classes.tsv'):
        owner = row['class']
        if owner in classes:
            raise Rejected('duplicate_class')
        classes[owner] = dict(file=row['file'], position=row['position'], methods={}, members={})
    for row in rows(folder / 'methods.tsv'):
        owner = row['class']
        slot = row['name'], row['signature']
        group = classes[owner]
        path, pos = row['position'].split(':', 1)
        if (
            path != group['file']
            or not re.fullmatch(r'[1-9]\d*:[1-9]\d*', pos)
            or slot in group['methods']
            or row['implementation'] not in ('body', 'abstract')
        ):
            raise Rejected('invalid_declaration')
        group['methods'][slot] = dict(
            owner=owner,
            entry=slot[0],
            signature=slot[1],
            file=path,
            position=pos,
            implementation=row['implementation'],
        )
    for row in rows(folder / 'members.tsv'):
        owner, source = row['class'], row['owner']
        group = classes[owner]['members']
        key = source, row['name'], row['signature']
        if row['origin'] not in ('class', 'interface') or row['implementation'] not in ('abstract', 'body'):
            raise Rejected('invalid_member')
        if source not in classes and row['origin'] == 'interface':
            method = dict(
                owner=source,
                entry=key[1],
                signature=key[2],
                file=None,
                position=None,
                implementation=row['implementation'],
            )
        else:
            method = classes[source]['methods'].get(key[1:])
        if key in group or not method or method['implementation'] != row['implementation']:
            raise Rejected('invalid_member')
        group[key] = dict(method, contract=row['contract'], origin=row['origin'])
    return classes


def resolve(records, classes):
    index = {}
    expected = {owner for owner, item in records.items() if item['level'] == 'L1'}
    if not expected.issubset(classes):
        raise Rejected('incomplete_hierarchy')
    for owner, item in sorted(records.items()):
        if item['level'] != 'L1':
            continue
        chain = [owner, *item['parents']]
        base = 'jd.plugins.' + ('PluginForHost' if item['kind'] == 'HostPlugin' else 'PluginForDecrypt')
        if chain[-1] != base or any(name not in classes for name in chain) or len(set(chain)) != len(chain):
            raise Rejected('incomplete_hierarchy')
        points = []
        held = item['rights']['decision'] != 'needs-method-review'
        slots = SLOTS[item['kind']]
        effective, other = {}, []
        group = classes[owner]
        if {key[1:] for key in group['members'] if key[0] == owner} != group['methods'].keys():
            raise Rejected('incomplete_declarations')
        for method in group['members'].values():
            source = method['owner']
            if method['origin'] == 'interface':
                reason = 'interface' if method['file'] else 'interface_not_indexed'
                other.append(dict(method, status='rights_hold' if held else reason))
                continue
            if source not in chain and source != 'jd.plugins.Plugin':
                raise Rejected('unexpected_parent')
            slot = method['entry'], method['contract']
            if slot not in slots:
                other.append(dict(method, status='rights_hold' if held else 'not_selected'))
                continue
            if slot in effective:
                raise Rejected('ambiguous_member')
            effective[slot] = method
        for slot in slots:
            if slot not in classes[base]['methods'] or slot not in effective:
                raise Rejected('missing_contract')
            method = effective[slot]
            source = method['owner']
            if held:
                reason = 'rights_hold'
            elif method['implementation'] != 'body':
                reason = 'abstract'
            elif source == base:
                reason = 'framework'
            elif source != owner:
                reason = 'parent'
            else:
                reason = 'awaiting_review'
            points.append(dict(method, status=reason))
        index[owner] = dict(
            kind=item['kind'],
            source=item['source'],
            parents=item['parents'],
            rights=item['rights'],
            entries=points,
            other_methods=other,
            declarations=list(classes[owner]['methods'].values()),
            full_class='not-tested',
            redistribution='HOLD',
        )
    return index


def approved(index, study, proofs, previous):
    if (
        study.get('schema') != 'entries/1'
        or study.get('revision') != 54386
        or study.get('purpose') != 'translation-only'
        or study.get('redistribution') != 'HOLD'
        or study.keys() != {'schema', 'revision', 'purpose', 'redistribution', 'entries'}
    ):
        raise Rejected('invalid_review')
    allowed = {}
    for item in study['entries']:
        owner = item['owner']
        key = owner, item['entry'], item['signature']
        if owner not in index or key in allowed:
            raise Rejected('unapproved_entry')
        record = index[owner]
        point = next((p for p in record['entries'] if (p['owner'], p['entry'], p['signature']) == key), None)
        if not point or point['status'] != 'awaiting_review':
            raise Rejected('unapproved_entry')
        path = 'src/' + owner.replace('.', '/') + '.java'
        proof = proofs[path]
        expected = dict(
            owner=owner,
            entry=point['entry'],
            signature=point['signature'],
            position=point['position'],
            sha256=record['source']['sha256'],
            approval='local-only',
            cases=[],
        )
        if (
            item != expected
            or path != 'src/' + point['file']
            or proof['sha256'] != item['sha256']
            or proof['revision'] != 54386
            or proof['review']['translation'] != 'HOLD'
            or proof['redistribution'] != 'HOLD'
            or proof['markers'] != ['GPL-3.0-or-later']
            or not proof['claims']
            or not proof['copyright_lines']
            or not re.fullmatch(r'jd\.plugins\.(?:hoster|decrypter)\.[A-Za-z_]\w{0,190}', owner, re.ASCII)
        ):
            raise Rejected('unapproved_entry')
        prior = previous.get(key, {})
        source = dict(
            repository='jdownloader/trunk',
            revision='r54386',
            file=path,
            sha256=item['sha256'],
            license=proof['markers'][0],
            copyright=' '.join(proof['claims']),
        )
        allowed[key] = (
            point,
            dict(
                item,
                source=source,
                kind='hoster' if record['kind'] == 'HostPlugin' else 'crawler',
                registered=prior.get('registered'),
                patterns=prior.get('patterns', []),
                origins=prior.get('origins', ['https://fixture.invalid']),
            ),
        )
    if not allowed:
        raise Rejected('empty_review')
    return list(allowed.values())


def compile_entry(point, item, cache, folder, tools):
    source = cache / 'full/trunk' / item['source']['file']
    prepared = cohort.prepare(item, source, folder)
    if not isinstance(prepared[1], Rejected):
        methods = lab.read_observation(prepared[1])[-1]
        if [(m[0], m[3], m[4]) for m in methods] != [(item['entry'], item['position'], item['signature'])]:
            raise Rejected('declaration_mismatch')
    if (folder / 'entry.sha256').read_text(encoding='ascii') != cohort.features.entry_receipt(item, folder):
        raise Rejected('changed_translation')
    try:
        result = cohort.compare(item, prepared, folder, tools)
    except Rejected as error:
        if error.reason not in ('unsupported_entry', 'unreviewed_pattern'):
            raise
        result = dict(conversion='refused', reason=error.reason, position=error.position or point['position'])
    if result['conversion'] == 'refused':
        if not result['position']:
            raise Rejected('missing_position')
        point.update(status='refused', reason=result['reason'], failure_at=result['position'])
    else:
        point.update(status='generated', hashes=result['hashes'])


def summarize(index, previous, results):
    counts, slots, rejected, sources = Counter(), Counter(), Counter(), Counter()
    if set(results) != {owner for owner, _, _ in previous} or not set(results).issubset(index):
        raise Rejected('invalid_regression')
    members = Counter()
    for owner, record in index.items():
        for method in record['other_methods'] + record['entries']:
            source = method['owner']
            if method['origin'] == 'interface':
                members['interface'] += 1
            elif source == owner:
                members['own'] += 1
            elif source in survey.BASES or source == 'jd.plugins.Plugin':
                members['framework'] += 1
            else:
                members['parent'] += 1
        reasons = []
        for point in record['entries']:
            status = point['status']
            slots[status] += 1
            source = point['owner']
            sources['own' if source == owner else 'framework' if source in survey.BASES else 'parent'] += 1
            if (
                source == owner
                and (owner, point['entry'], point['signature']) in previous
                and (status != 'generated' or point['hashes'] != results[owner]['hashes'])
            ):
                raise Rejected('regeneration_mismatch')
            if status == 'generated':
                continue
            if status == 'refused':
                if not point.get('reason') or not re.fullmatch(
                    r'[1-9]\d*:[1-9]\d*', point.get('failure_at', '')
                ):
                    raise Rejected('invalid_refusal')
                rejected[point['reason']] += 1
                reasons.append(point['reason'])
            elif status in ('rights_hold', 'parent', 'framework', 'abstract', 'awaiting_review'):
                reasons.append(status)
            else:
                raise Rejected('invalid_status')
        reason = next((r for r in reasons if r != 'framework'), 'framework' if reasons else 'entries_only')
        counts[reason] += 1
        record['reason'] = reason
        record['tested_methods'] = [name for name_owner, name, _ in previous if name_owner == owner]
        record['tested_signatures'] = [
            [name, sig] for name_owner, name, sig in previous if name_owner == owner
        ]
    return dict(
        classes=len(index),
        reasons=counts,
        slots=slots,
        implementations=sources,
        members=members,
        refusals=rejected,
        tested_features=len(previous),
        full_class_verified=0,
        redistribution=0,
    )


def reviewed(cache, path, key):
    coverage.private_input(cache, path)
    digest = batch.read(batch.DATA / 'studies.json')[key]
    if path.stat().st_size > 2**20 or path.parent != cache:
        raise Rejected('invalid_review')
    raw = path.read_bytes()
    if sha256(raw).hexdigest() != digest:
        raise Rejected('changed_review')
    return digest, lab.read_observation(raw)


def run(cache, inventory, ledger, edges, comparison, review, baseline, destination):
    os.umask(0o077)
    compiled = destination.with_name(destination.name + '-translation')
    tested = destination.with_name(destination.name + '-regression')
    for directory in (destination, compiled, tested):
        survey.private_output(cache, directory)
    digest, selection = reviewed(cache, review, 'entries')
    previous_digest, plan = reviewed(cache, baseline, 'L1')
    inputs = (cache, inventory, ledger, edges, comparison)
    records = survey.inspect(*inputs)['records']
    proofs = batch.checked_rows(ledger, batch.read(batch.DATA / 'plugins.json')['sha256']['rights.jsonl'])
    rights = {r['path']: r for r in proofs if r['project'] == 'trunk'}
    cohort.check_scope(plan, records, rights, 'L1')
    prior = {(i['owner'], i['entry'], cohort.feature.SIGNALS[i['entry']][0]): i for i in plan['entries']}
    targets = sorted(name for name, record in records.items() if record['level'] == 'L1')
    launch(cache, 'entries', destination, entry_owners=targets)
    coverage.private_input(cache, destination, tree=True)
    if (destination / 'owners.txt').read_text(encoding='ascii').splitlines() != targets:
        raise Rejected('changed_owners')
    index = resolve(records, declarations(destination))
    if Counter(i['kind'] for i in index.values()) != {'HostPlugin': 84, 'DecrypterPlugin': 20}:
        raise Rejected('inventory_mismatch')
    allowed = approved(index, selection, rights, prior)
    launch(cache, 'features', compiled, study=(review, digest))
    coverage.private_input(cache, compiled, tree=True)
    if {f.name for f in compiled.iterdir()} != {'guard.json', *(str(i) for i in range(len(allowed)))}:
        raise Rejected('unexpected_output')
    with TemporaryDirectory(dir=cache) as temp:
        tools = driver.build(Path(temp))
        for i, (point, item) in enumerate(allowed):
            compile_entry(point, item, cache, compiled / str(i), tools)
    regression = cohort.run(*inputs, baseline, previous_digest, tested, 'L1')
    coverage.private_input(cache, tested, tree=True)
    result = batch.read(tested / 'results.json')
    if result['review'] != previous_digest or cohort.finalize(plan, result['results']) != regression:
        raise Rejected('invalid_regression')
    summary = summarize(index, prior, result['results'])
    summary['regression'] = regression
    report = dict(schema='entries/1', review=digest, baseline=previous_digest, entries=index, summary=summary)
    with (destination / 'index.json').open('x', encoding='utf-8') as out:
        json.dump(report, out, sort_keys=True)
    return report


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__, exit_on_error=False)
    for name in ('cache', 'inventory', 'ledger', 'edges', 'comparison', 'review', 'baseline', 'destination'):
        parser.add_argument(name, type=Path)
    try:
        print(json.dumps(run(**vars(parser.parse_args()))['summary'], sort_keys=True))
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
        RuntimeError,
        argparse.ArgumentError,
    ):
        sys.exit('entry analysis failed')
