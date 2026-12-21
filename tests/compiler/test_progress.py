from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from compiler import cohort, progress
from compiler.lower import Rejected


class Progress(unittest.TestCase):
    def setUp(self):
        self.records = {}
        self.studies = {}
        for index, level in enumerate(('L1', 'L2', 'L2', 'L2'), 1):
            name = f'owner{index}'
            origin = dict(sha256=name)
            row = dict(
                level=level,
                scope=None,
                rank=index,
                kind='HostPlugin',
                source=origin,
                full_class='unmeasured',
                redistribution='HOLD',
                rights=dict(decision='needs-method-review'),
                parents=[],
                parent_calls=[],
                api_surface=[],
                branches=0,
                calls=1,
                priority=level,
                domains=['fixture.invalid'],
            )
            self.records[name] = row
            if index == 3:
                row['scope'] = dict(methods=['old'], cases=[1, 2])
                row['variants'] = {rt: dict(status='equal') for rt in ('dsl', 'wasm')}
            elif index == 4:
                row['rights']['decision'] = 'rights-hold'
            else:
                spec = dict(entries=[dict(owner=name, entry='title', cases=[1], sha256=name)])
                result = dict(
                    conversion='generated',
                    java=[dict(requests=[])],
                    variants={rt: [dict(result=dict(requests=[]), status='equal')] for rt in ('dsl', 'wasm')},
                )
                table = {name: result}
                self.studies[level] = (spec, dict(results=table, summary=cohort.finalize(spec, table)))
        self.prior = {
            'owner1': dict(
                source=dict(sha256='owner1'),
                tested_methods=['title'],
                reason='parent',
                entries=[dict(status='parent'), dict(status='refused')],
                full_class='not-tested',
                redistribution='HOLD',
            )
        }

    def test_baseline_replay(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(progress.batch, 'run') as rerun,
            patch.object(progress.coverage, 'private_input') as check_private,
        ):
            root = Path(directory).resolve()
            old, new = root / 'previous', root / 'replayed'
            for folder in (old, new):
                folder.mkdir(mode=0o700)
                for name in ('index.json', 'summary.json'):
                    (folder / name).touch(mode=0o600)
            args = (root, 'inventory', 'ledger', old, new)
            progress.repeat_baseline(*args)
            rerun.assert_called_once_with(root, 'ledger', 'inventory', new)
            check_private.assert_called_once_with(root, new, tree=True)
            for name in ('index.json', 'summary.json'):
                (new / name).write_bytes(b'changed')
                self.assertRaisesRegex(Rejected, 'baseline_mismatch', progress.repeat_baseline, *args)
                (new / name).write_bytes(b'')

    def test_comparison_denominators(self):
        summary, data, page = progress.combine(self.records, self.studies, self.prior)
        total = summary['total']
        self.assertEqual(
            (total['before'], total['verified'], total['untested'], total['cases']), (2, 3, 1, 4)
        )
        self.assertEqual(summary['full_class_verified'], 0)
        self.assertEqual(summary['levels']['L2']['candidates'], 3)
        self.assertEqual(data['owner4']['gaps'], 'rights-hold')
        self.assertEqual(data['owner1']['entry_stop'], 'parent')
        self.assertEqual(
            (data['owner1']['translation'], data['owner1']['entry_refused']), ('selected-methods', 1)
        )
        self.assertEqual(
            (total['translated_classes'], total['refused_only'], total['not_attempted']), (3, 0, 1)
        )
        self.assertEqual(
            (total['translated_before'], total['refused_only_before'], total['not_attempted_before']),
            (2, 0, 2),
        )
        self.assertEqual(len(data), 4)
        self.assertIn('owner2', page)

    def test_static_refusal(self):
        row = self.records['owner4']
        row.update(level='L1', rights=dict(decision='needs-method-review'))
        self.prior['owner4'] = dict(self.prior['owner1'], source=row['source'], tested_methods=[])
        summary, data, _ = progress.combine(self.records, self.studies, self.prior)
        self.assertEqual(data['owner4']['translation'], 'refused')
        self.assertEqual(summary['total']['refused_only'], 1)
        self.assertEqual(summary['total']['not_attempted'], 0)
        self.assertEqual(summary['total']['untested'], 1)
        self.prior['owner4'] = {}
        self.assertRaisesRegex(
            Rejected, 'inconsistent_entries', progress.combine, self.records, self.studies, self.prior
        )

    def add_identifiers(self, rank, level):
        owner = f'owner{rank}'
        plan, report = self.studies['L2']
        item = dict(plan['entries'][0], owner=owner, sha256=owner, entry='getFID', patterns=[])
        self.records[owner] = dict(
            self.records['owner2'], source=dict(sha256=owner), level=level, priority=level, rank=rank
        )
        results = {owner: report['results']['owner2']}
        self.studies[level + '-identifiers'] = dict(entries=[item]), dict(report, results=results)

    def test_additive_identifiers(self):
        self.add_identifiers(4, 'L2')
        summary, details, _ = progress.combine(self.records, self.studies, self.prior)
        total = summary['total']
        self.assertEqual((total['before'], total['verified'], total['methods'], total['cases']), (3, 4, 4, 5))
        self.assertEqual((total['translated_before'], total['not_attempted_before']), (3, 1))
        self.assertTrue(details['owner2']['before'])
        self.assertFalse(details['owner4']['before'])
        self.assertEqual(details['owner4']['full_class'], 'unmeasured')
        self.assertEqual(details['owner4']['java_required'], 'unmeasured')
        self.assertEqual(details['owner4']['redistribution'], 'HOLD')
        self.studies['L2-identifiers'] = self.studies['L2']
        self.assertRaisesRegex(
            Rejected, 'invalid_assignment', progress.combine, self.records, self.studies, self.prior
        )

    def test_extended_identifiers(self):
        self.add_identifiers(4, 'L2')
        self.add_identifiers(5, 'L3')
        self.add_identifiers(6, 'L4')
        summary, details, _ = progress.combine(self.records, self.studies, self.prior)
        total = summary['total']
        self.assertEqual((total['candidates'], total['before'], total['verified'], total['cases']), (6, 4, 6, 7))
        self.assertTrue(details['owner4']['before'])
        for owner in ('owner5', 'owner6'):
            self.assertFalse(details[owner]['before'])
            self.assertEqual(details[owner]['full_class'], 'unmeasured')
            self.assertEqual(details[owner]['java_required'], 'unmeasured')
            self.assertEqual(details[owner]['redistribution'], 'HOLD')
        for key in ('L2-identifiers', 'L3-identifiers', 'L4-identifiers'):
            incomplete = dict(self.studies)
            del incomplete[key]
            with self.subTest(key=key), self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
                progress.combine(self.records, incomplete, self.prior)
        mixed = dict(self.studies)
        mixed['L4-identifiers'] = self.studies['L3-identifiers']
        with self.assertRaisesRegex(Rejected, 'invalid_assignment'):
            progress.combine(self.records, mixed, self.prior)
        empty = dict(entries=[])
        mixed['L4-identifiers'] = empty, dict(results={}, summary=cohort.finalize(empty, {}))
        with self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
            progress.combine(self.records, mixed, self.prior)
        self.studies['L4-identifiers'][0]['entries'][0]['entry'] = 'getURLTitle'
        with self.assertRaisesRegex(Rejected, 'invalid_assignment'):
            progress.combine(self.records, self.studies, self.prior)

    def test_extensions_require_previous_plan(self):
        for previous, extra in [(None, ['L3', 'L4']), ('L2', ['L3'])]:
            with self.subTest(extra=extra), self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
                progress.run(*([None] * 9), identifiers=previous, extended_identifiers=extra)
        with self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
            progress.run(*([None] * 9), identifiers='L2', crawler_status='status')
        with self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
            progress.run(*([None] * 9), identifiers='L2', extended_identifiers=['L3', 'L4'], end_anchors='anchor')

    def test_repeated_owner_stops_before_replay(self):
        def review(cache, path, key):
            owner = 'L1' if key == 'crawler-status' else key
            return 'digest', dict(entries=[dict(owner=owner)])

        with (
            TemporaryDirectory() as directory,
            patch.object(progress.survey, 'private_output'),
            patch.object(progress.survey, 'inspect', return_value=dict(records=range(1782))),
            patch.object(progress.survey, 'totals', return_value=dict(levels={
                'L2': dict(HostPlugin=625, DecrypterPlugin=305)
            })),
            patch.object(cohort, 'reviewed', side_effect=review),
            patch.object(progress, 'repeat_baseline') as replay,
        ):
            root = Path(directory)
            with self.assertRaisesRegex(Rejected, 'invalid_assignment'):
                progress.run(*([root] * 9), identifiers=root, extended_identifiers=[root, root], crawler_status=root)
            replay.assert_not_called()

    def add_status_study(self):
        self.add_identifiers(4, 'L2')
        self.add_identifiers(5, 'L3')
        self.add_identifiers(6, 'L4')
        owner = 'owner7'
        row = dict(self.records['owner1'], source=dict(sha256=owner), rank=7, kind='DecrypterPlugin')
        self.records[owner] = row
        self.prior[owner] = dict(self.prior['owner1'], source=row['source'], tested_methods=[], entries=[])
        plan, report = self.studies['L1']
        item = dict(plan['entries'][0], owner=owner, sha256=owner, entry='isOffline')
        self.studies['crawler-status'] = dict(entries=[item]), dict(report, results={owner: report['results']['owner1']})
        return owner, item

    def add_end_anchors(self):
        self.add_status_study()
        owner = 'owner8'
        self.records[owner] = dict(self.records['owner5'], source=dict(sha256=owner), rank=8)
        item = dict(
            owner=owner, entry='getFID', sha256=owner, patterns=[['/u/([0-9]+)$', 34]],
            cases=['/u/1', '/u/23', '/u/1x', '/other'],
        )
        java = [
            dict(requests=[], scalar=dict(kind='text' if value else 'null', value=value))
            for value in ('1', '23', '', '')
        ]
        trials = [dict(status='equal', result=event) for event in java]
        plan = dict(entries=[item])
        results = {owner: dict(conversion='generated', java=java, variants=dict(dsl=trials, wasm=trials))}
        self.studies['end-anchors'] = plan, dict(results=results, summary=cohort.finalize(plan, results))
        return owner, item, java

    def test_end_anchor_progress(self):
        owner, item, java = self.add_end_anchors()
        summary, details, _ = progress.combine(self.records, self.studies, self.prior)
        self.assertEqual((summary['total']['before'], summary['total']['verified']), (7, 8))
        self.assertTrue(details['owner7']['before'])
        self.assertFalse(details[owner]['before'])
        self.assertEqual(details[owner]['methods'], ['getFID'])
        with patch.dict(item, patterns=[]), self.assertRaisesRegex(Rejected, 'invalid_assignment'):
            progress.combine(self.records, self.studies, self.prior)
        with patch.dict(java[0], scalar=dict(kind='null', value='')), self.assertRaisesRegex(
            Rejected, 'invalid_anchor_cases'
        ):
            progress.combine(self.records, self.studies, self.prior)
        del self.studies['crawler-status']
        with self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
            progress.combine(self.records, self.studies, self.prior)

    def test_duplicate_study_flags(self):
        with TemporaryDirectory() as tmp:
            args = [sys.executable, '-B', '-m', 'compiler.progress', *([tmp] * 8), str(Path(tmp) / 'out')]
            for flag in ('--identifiers', '--extended-identifiers', '--crawler-status', '--end-anchors',
                         '--resume-policy', '--chunk-policy', '--inherited-capture'):
                count = 2 if flag == '--extended-identifiers' else 1
                with self.subTest(flag=flag):
                    result = subprocess.run(
                        [*args, flag, *(['first'] * count), flag, *(['second'] * count)],
                        capture_output=True, text=True, timeout=15,
                    )
                    self.assertEqual((result.returncode, result.stdout, result.stderr), (1, '', 'duplicate_study\n'))
                    self.assertEqual(list(Path(tmp).iterdir()), [])

    def add_policy(self, rank, key, entry, path, kind, values):
        owner = f'owner{rank}'
        self.records[owner] = dict(self.records['owner6'], source=dict(sha256=owner), rank=rank)
        cases = [
            dict(url='https://fixture.invalid' + path, args=[mode], page=None)
            for mode in ('GUEST', 'FREE', 'PREMIUM', 'LIFETIME')
        ]
        item = dict(owner=owner, sha256=owner, entry=entry, kind='hoster', patterns=[],
                    origins=['https://fixture.invalid'], registered=None, cases=cases)
        java = [dict(requests=[], scalar=dict(kind=kind, value=v)) for v in values]
        trials = [dict(status='equal', result=r) for r in java]
        plan = dict(entries=[item])
        results = {owner: dict(conversion='generated', java=java, responses=[[], [], [], []],
                               variants=dict(dsl=trials, wasm=trials))}
        self.studies[key] = plan, dict(results=results, summary=cohort.finalize(plan, results))
        return owner, cases

    def add_resume(self):
        self.add_end_anchors()
        return self.add_policy(9, 'resume-policy', 'isResumeable', '/resume', 'bool', ('false', 'true', 'true', 'false'))

    def test_resume_progress(self):
        owner, cases = self.add_resume()
        summary, details, _ = progress.combine(self.records, self.studies, self.prior)
        self.assertEqual((summary['total']['before'], summary['total']['verified']), (8, 9))
        self.assertTrue(details['owner8']['before'])
        self.assertFalse(details[owner]['before'])
        self.assertEqual(details[owner]['methods'], ['isResumeable'])
        with patch.dict(cases[0], args=['OTHER']), self.assertRaisesRegex(Rejected, 'invalid_assignment'):
            progress.combine(self.records, self.studies, self.prior)
        del self.studies['end-anchors']
        with self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
            progress.combine(self.records, self.studies, self.prior)
        with self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
            progress.run(*([None] * 9), resume_policy='policy')

    def test_chunk_progress(self):
        self.add_resume()
        owner, cases = self.add_policy(10, 'chunk-policy', 'getMaxChunks', '/chunks', 'i32', ('1', '-2', '0', '3'))
        summary, details, _ = progress.combine(self.records, self.studies, self.prior)
        self.assertEqual((summary['total']['before'], summary['total']['verified']), (9, 10))
        self.assertTrue(details['owner9']['before'])
        self.assertFalse(details[owner]['before'])
        self.assertEqual(details[owner]['methods'], ['getMaxChunks'])
        with patch.dict(cases[0], url='https://fixture.invalid/resume'), self.assertRaisesRegex(Rejected, 'invalid_assignment'):
            progress.combine(self.records, self.studies, self.prior)
        del self.studies['resume-policy']
        with self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
            progress.combine(self.records, self.studies, self.prior)
        with self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
            progress.run(*([None] * 9), chunk_policy='policy')

    def test_crawler_status_is_separate_from_l1_history(self):
        owner, item = self.add_status_study()
        summary, details, _ = progress.combine(self.records, self.studies, self.prior)
        self.assertEqual((summary['total']['before'], summary['total']['verified']), (6, 7))
        self.assertTrue(details['owner6']['before'])
        self.assertFalse(details[owner]['before'])
        self.assertEqual(details[owner]['methods'], ['isOffline'])
        self.prior[owner]['tested_methods'] = ['isOffline']
        with self.assertRaisesRegex(Rejected, 'inconsistent_entries'):
            progress.combine(self.records, self.studies, self.prior)
        self.prior[owner]['tested_methods'] = []
        item['entry'] = 'isSelfhosted'
        with self.assertRaisesRegex(Rejected, 'invalid_assignment'):
            progress.combine(self.records, self.studies, self.prior)

    def test_missing_or_changed_study(self):
        self.assertRaises(Rejected, progress.combine, self.records, {'L1': self.studies['L1']}, self.prior)
        self.assertRaises(Rejected, progress.combine, self.records, self.studies, {})
        self.assertRaises(Rejected, progress.combine, self.records, {'L2': self.studies['L2']}, self.prior)
        row = self.records['owner2']
        row['redistribution'] = 'approved'
        self.assertRaisesRegex(
            Rejected, 'scope_expansion', progress.combine, self.records, self.studies, self.prior
        )
        row['redistribution'] = 'HOLD'
        row['source']['sha256'] = 'changed'
        self.assertRaisesRegex(
            Rejected, 'invalid_assignment', progress.combine, self.records, self.studies, self.prior
        )
        row['source']['sha256'] = 'owner2'
        self.studies['L2'][1]['results']['owner2']['variants']['wasm'][0]['result']['requests'].append(
            'extra'
        )
        self.assertRaisesRegex(
            Rejected, 'invalid_success', progress.combine, self.records, self.studies, self.prior
        )
