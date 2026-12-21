"""Repeat approved cohorts and rebuild a private function-level coverage ledger."""

import argparse
from collections import Counter
import json
import os
from pathlib import Path
import subprocess
import sys

from compiler import batch, classes, cohort, coverage, dashboard, entries, survey
from compiler.lower import Rejected


def repeat_baseline(cache, inventory, ledger, comparison, fresh):
    batch.run(cache, ledger, inventory, fresh)
    coverage.private_input(cache, fresh, tree=True)
    for name in ('index.json', 'summary.json'):
        if batch.digest(fresh / name) != batch.digest(comparison / name):
            raise Rejected('baseline_mismatch')


def combine(records, groups, entry_map):
    counts = {level: Counter() for level in {r['level'] for r in records.values()}}
    selected, outcomes = {}, {}
    required = {'L1'}
    for latest in (
        ('L2',), (cohort.IDENTIFIERS,), cohort.EXTENDED_IDENTIFIERS,
        (cohort.CRAWLER_STATUS,), (cohort.END_ANCHORS,), (cohort.RESUME_POLICY,), (cohort.CHUNK_POLICY,),
        (cohort.INHERITED,),
    ):
        required.update(latest)
        if groups.keys() == required:
            break
    else:
        raise Rejected('incomplete_comparison')
    added = {owner for key in latest for owner in groups[key][1]['results']}
    if set(entry_map) != {owner for owner, r in records.items() if r['level'] == 'L1'}:
        raise Rejected('incomplete_entries')
    for key, (plan, report) in groups.items():
        results = report['results']
        summary = cohort.finalize(plan, results)
        if not results or summary != report['summary'] or summary['verified'] != summary['classes']:
            raise Rejected('incomplete_comparison')
        for item in plan['entries']:
            owner = item['owner']
            row = records.get(owner)
            if (
                not row
                or not cohort.assigned(key, row, item)
                or row['scope']
                or owner in selected
                or row['rights']['decision'] != 'needs-method-review'
                or item['sha256'] != row['source']['sha256']
            ):
                raise Rejected('invalid_assignment')
            selected[owner] = item
            outcomes[owner] = results[owner]
    original_l1 = groups['L1'][1]['results']
    details = {}
    for owner, row in records.items():
        level, scope = row['level'], row['scope']
        old = entry_map.get(owner)
        if level == 'L1' and (
            not old
            or old['source'] != row['source']
            or old['tested_methods'] != ([selected[owner]['entry']] if owner in original_l1 else [])
            or not old.get('reason')
            or old['full_class'] != 'not-tested'
            or old['redistribution'] != 'HOLD'
        ):
            raise Rejected('inconsistent_entries')
        static = Counter(point['status'] for point in old['entries']) if old else Counter()
        attempted = static['generated'] + static['refused']
        before = bool(scope) or (owner in selected and owner not in added)
        if scope:
            methods, n = scope['methods'], len(scope['cases'])
            if not n or not methods or any(row['variants'][rt]['status'] != 'equal' for rt in batch.RUNTIMES):
                raise Rejected('incomplete_baseline')
        elif owner in selected:
            item = selected[owner]
            methods, n = [item['entry']], len(item['cases'])
        else:
            methods, n = [], 0
        reason = (
            'other-methods'
            if n
            else (
                'rights-hold'
                if row['rights']['decision'] == 'rights-hold'
                else 'unregistered'
                if not row['domains']
                else 'no-reviewed-cases'
            )
        )
        if row['full_class'] != 'unmeasured' or row['redistribution'] != 'HOLD':
            raise Rejected('scope_expansion')
        counts[level].update(
            candidates=1,
            before=int(before),
            verified=int(bool(n)),
            methods=len(methods),
            cases=n,
            untested=int(not n),
            translated_before=int(before or static['generated'] > 0),
            refused_only_before=int(not before and static['refused'] > 0 and not static['generated']),
            not_attempted_before=int(not before and not attempted),
            translated_classes=int(bool(n) or static['generated'] > 0),
            refused_only=int(not n and static['refused'] > 0 and not static['generated']),
            not_attempted=int(not n and not attempted),
            **{reason: 1},
        )
        details[owner] = dict(
            level=level,
            kind=row['kind'],
            rank=row['rank'],
            source=row['source'],
            rights=row['rights']['decision'],
            inheritance=row['parents'],
            branches=row['branches'],
            signatures=len(row['api_surface']),
            calls=row['calls'],
            priority=row['priority'],
            before=before,
            methods=methods,
            inputs=n,
            gaps=reason,
            translation='selected-methods'
            if n
            else 'generated'
            if static['generated']
            else 'refused'
            if attempted
            else 'not-run',
            entry_generated=static['generated'],
            entry_refused=static['refused'],
            entry_stop=old['reason'] if old else None,
            full_class='unmeasured',
            java_required='unmeasured',
            redistribution='HOLD',
        )
        if owner in selected and 'declaration' in selected[owner]:
            details[owner]['declaration'] = selected[owner]['declaration']
    total = Counter()
    for group in counts.values():
        total.update(group)
    summary = dict(levels=counts, total=total, full_class_verified=0, redistribution=0)
    if cohort.INHERITED in groups:
        inherited = [r for r in details.values() if 'declaration' in r]
        summary['inherited'] = dict(
            receivers=len(inherited), cases=sum(r['inputs'] for r in inherited),
            declarations=len({tuple(sorted(r['declaration'].items())) for r in inherited}),
        )
    return summary, details, dashboard.render(records, list(selected.values()), outcomes)


def run(
    cache, inventory, ledger, edges, comparison, review, l1, l2, destination,
    identifiers=None, extended_identifiers=None, crawler_status=None, end_anchors=None, resume_policy=None,
    chunk_policy=None, inherited_capture=None, class_audit=False,
):
    plans = {} if identifiers is None else {cohort.IDENTIFIERS: identifiers}
    if extended_identifiers is not None:
        if not plans or len(extended_identifiers) != len(cohort.EXTENDED_IDENTIFIERS):
            raise Rejected('incomplete_comparison')
        plans.update(zip(cohort.EXTENDED_IDENTIFIERS, extended_identifiers, strict=True))
    if crawler_status is not None:
        if extended_identifiers is None:
            raise Rejected('incomplete_comparison')
        plans[cohort.CRAWLER_STATUS] = crawler_status
    if end_anchors is not None:
        if crawler_status is None:
            raise Rejected('incomplete_comparison')
        plans[cohort.END_ANCHORS] = end_anchors
    if resume_policy is not None:
        if end_anchors is None:
            raise Rejected('incomplete_comparison')
        plans[cohort.RESUME_POLICY] = resume_policy
    if chunk_policy is not None:
        if resume_policy is None:
            raise Rejected('incomplete_comparison')
        plans[cohort.CHUNK_POLICY] = chunk_policy
    if inherited_capture is not None:
        if chunk_policy is None:
            raise Rejected('incomplete_comparison')
        plans[cohort.INHERITED] = inherited_capture
    if class_audit and inherited_capture is None:
        raise Rejected('incomplete_comparison')
    os.umask(0o077)
    low = destination.with_name(destination.name + '-entries')
    high = destination.with_name(destination.name + '-l2')
    for directory in (destination, low, high):
        survey.private_output(cache, directory)
    inputs = cache, inventory, ledger, edges, comparison
    analysis = survey.inspect(*inputs)
    records = analysis['records']
    levels = survey.totals(analysis)['levels']
    if len(records) != 1782 or (levels['L2']['HostPlugin'], levels['L2']['DecrypterPlugin']) != (625, 305):
        raise Rejected('inventory_mismatch')
    previous, current = cohort.reviewed(cache, l1, 'L1'), cohort.reviewed(cache, l2, 'L2')
    pending = []
    for key, path in plans.items():
        suffix = 'identifiers' if key == cohort.IDENTIFIERS else key.lower()
        extra = destination.with_name(destination.name + '-' + suffix)
        survey.private_output(cache, extra)
        pending.append((key, path, extra, cohort.reviewed(cache, path, key)))
    all_plans = [previous[1], current[1], *(approved[1] for _, _, _, approved in pending)]
    owners = [item['owner'] for plan in all_plans for item in plan['entries']]
    if len(owners) != len(set(owners)):
        raise Rejected('invalid_assignment')
    fresh = destination.with_name(destination.name + '-baseline')
    repeat_baseline(cache, inventory, ledger, comparison, fresh)
    inputs = cache, inventory, ledger, edges, fresh
    mapped = entries.run(*inputs, review, l1, low, all_receivers=class_audit)
    latest = cohort.run(*inputs, l2, current[0], high, 'L2')
    runs = [
        ('L1', previous, low.with_name(low.name + '-regression'), mapped['summary']['regression']),
        ('L2', current, high, latest),
    ]
    receipts = {}
    for key, path, extra, additional in pending:
        level = key.removesuffix('-identifiers')
        outcome = cohort.run(
            *inputs, path, additional[0], extra, level, prior_l2=l2 if level == 'L2' else None, receipts=receipts
        )
        runs.append((key, additional, extra, outcome))
    groups = {}
    reviews = {'entries': mapped['review']}
    for key, (digest, plan), path, expected in runs:
        coverage.private_input(cache, path, tree=True)
        if key in cohort.DEFERRED:
            report = cohort.policy_report(path, receipts[key])
        else:
            report = batch.read(path / 'results.json')
        if report['review'] != digest or report['summary'] != expected:
            raise Rejected('changed_receipt')
        for i, item in enumerate(plan['entries']):
            cohort.check_references(
                item, path / str(i), report['results'].get(item['owner'], {}), receipts.get(key)
            )
        groups[key] = plan, report
        reviews[key] = digest
    coverage.private_input(cache, low, tree=True)
    if (
        mapped != batch.read(low / 'index.json')
        or mapped['baseline'] != previous[0]
        or mapped['review'] != batch.read(batch.DATA / 'studies.json')['entries']
    ):
        raise Rejected('changed_receipt')
    summary, details, page = combine(records, groups, mapped['entries'])
    if class_audit:
        pin = batch.read(batch.DATA / 'classes.json')['sha256']
        summary['classes'] = classes.inventory(
            records, entries.declarations(low), details, mapped, groups, analysis['snapshot'], pin
        )
    if summary['total']['verified'] <= summary['total']['before']:
        raise Rejected('no_new_features')
    destination.mkdir(mode=0o700)
    with (destination / 'index.json').open('x', encoding='utf-8') as out:
        json.dump(
            dict(
                schema='coverage/3' if class_audit else 'coverage/2',
                snapshot=analysis['snapshot'],
                summary=summary,
                records=details,
                reviews=reviews,
            ),
            out,
            sort_keys=True,
        )
    with (destination / 'dashboard.html').open('x', encoding='utf-8', newline='\n') as out:
        out.write(page)
    return summary


class StudyPath(argparse.Action):
    def __call__(self, parser, namespace, values, option_string=None):
        if getattr(namespace, self.dest) is not None:
            raise Rejected('duplicate_study')
        setattr(namespace, self.dest, values)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__, exit_on_error=False)
    for name in ('cache', 'inventory', 'ledger', 'edges', 'comparison', 'review', 'l1', 'l2', 'destination'):
        parser.add_argument(name, type=Path)
    parser.add_argument('--identifiers', type=Path, action=StudyPath,
                        help='also compare the reviewed L2 getFID study')
    parser.add_argument('--extended-identifiers', nargs=2, type=Path, action=StudyPath, metavar=('L3', 'L4'),
                        help='add the reviewed L3 and L4 getFID studies after --identifiers')
    parser.add_argument('--crawler-status', type=Path, action=StudyPath,
                        help='add the reviewed Crawler isOffline study after --extended-identifiers')
    parser.add_argument('--end-anchors', type=Path, action=StudyPath,
                        help='add the reviewed end-anchored getFID study after --crawler-status')
    parser.add_argument('--resume-policy', type=Path, action=StudyPath,
                        help='add offline resume decisions by synthetic category after --end-anchors')
    parser.add_argument('--chunk-policy', type=Path, action=StudyPath,
                        help='add signed chunk values by synthetic category after --resume-policy')
    parser.add_argument('--inherited-capture', type=Path, action=StudyPath,
                        help='compare a reviewed parent method on each approved child after --chunk-policy')
    parser.add_argument('--class-audit', action='store_true', help='assess all effective slots after --inherited-capture')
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
        RuntimeError,
        argparse.ArgumentError,
    ):
        sys.exit('progress verification failed')
