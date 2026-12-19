from contextlib import redirect_stdout
from copy import deepcopy
from io import StringIO
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from compiler import batch, coverage, lab
from compiler.lower import Rejected


def inventory():
    pin = dict(uuid='sample', revision=1)
    items, ledger = [], []
    for n, (owner, (_, methods)) in enumerate([*lab.ENTRIES.items(), ('local.Other', ('', 'HOLD'))]):
        registered = owner in lab.ENTRIES
        file = f'Item{n}.java'
        path = 'src/' + file
        ref = dict(last_change=1, revision=1, sha256=str(n) * 64)
        level, reason = batch.classify(registered, 8, set())
        items.append(
            dict(
                **ref,
                **{'class': owner},
                file=file,
                ledger_path=path,
                status='candidate',
                rights='HOLD',
                kind='HostPlugin',
                level=level,
                reason=reason,
                signals=[],
                branches=8,
                entries=[dict(name='item.invalid')] * 3 if registered else [],
            )
        )
        ledger.append(
            dict(
                **ref,
                project='trunk',
                path=path,
                uuid=pin['uuid'],
                redistribution='HOLD',
                review=dict(
                    translation=methods,
                    compatibility='isolated-sample' if registered else 'HOLD',
                ),
            )
        )
    items.append(dict(status='abstract'))
    return items, ledger, pin, 4


class Batch(unittest.TestCase):
    def test_fixed_denominators(self):
        rows = batch.inventory(*inventory())
        self.assertEqual(len(rows), 4)
        self.assertEqual(len(rows['local.Other']['domains']), 0)
        self.assertIn('not-registered', rows['local.Other']['gaps'])
        for mutate in (
            lambda items, ledger: items.append(items[0]),
            lambda items, ledger: items.pop(0),
            lambda items, ledger: items[1].update(level='L3'),
            lambda items, ledger: ledger.append(ledger[2]),
            lambda items, ledger: ledger[0].update(uuid='changed'),
            lambda items, ledger: ledger[2].update(sha256='f' * 64),
            lambda items, ledger: ledger[1]['review'].update(translation='HOLD'),
        ):
            items, ledger, pin, total = inventory()
            mutate(items, ledger)
            with self.assertRaises(Rejected):
                batch.inventory(items, ledger, pin, total)

    def test_untrusted_experiment_aborts(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            for message in ('changed build inputs', 'changed runtime', 'changed image'):
                with (
                    patch.object(lab, 'launch', side_effect=ValueError(message)),
                    self.assertRaisesRegex(Rejected, '^experiment_integrity$'),
                ):
                    lab.experiment(root, {}, root / 'out')
                self.assertFalse((root / 'out').exists())

            for reason in ('tree_mismatch', 'source_mismatch', 'manifest_mismatch', 'nondeterministic'):
                with (
                    patch.object(lab, 'launch'),
                    patch.object(lab, 'build', return_value=(None, None)),
                    patch.object(lab, 'lower', side_effect=Rejected(reason)),
                    self.assertRaisesRegex(Rejected, '^experiment_integrity$'),
                ):
                    lab.experiment(root, {next(iter(lab.ENTRIES)): {}}, root / 'out')
                self.assertFalse((root / 'out').exists())

            with (
                redirect_stdout(StringIO()),
                patch.object(lab, 'launch', side_effect=FileNotFoundError()),
                self.assertRaisesRegex(Rejected, 'incomplete_comparison'),
            ):
                lab.experiment(root, {}, root / 'out')
            with self.assertRaisesRegex(Rejected, 'missing_observations'):
                batch.evaluate('dsl', root / 'out', batch.inventory(*inventory()))

    def test_failed_comparison_registry(self):
        rows = batch.inventory(*inventory())
        oracles = {}
        with TemporaryDirectory() as temp:
            for runtime in batch.RUNTIMES:
                folder = Path(temp) / runtime
                folder.mkdir()
                (folder / 'translation-error').write_bytes(
                    b'decrypter/PinterestComShorturl\nJD2J_REJECT unsupported syntax at 3:2\n'
                )
                with (
                    patch.object(lab, 'launch', side_effect=RuntimeError()),
                    redirect_stdout(StringIO()),
                    self.assertRaises(Rejected),
                ):
                    lab.experiment(folder.parent, {}, folder, runtime)
                oracles[runtime] = batch.evaluate(runtime, folder, rows)
                (folder / 'java.json').write_bytes(b'changed')
                with self.assertRaisesRegex(Rejected, 'missing_observations'):
                    batch.evaluate(runtime, folder, rows)
                (folder / 'java.json').unlink()
                summary = batch.read(folder / 'summary.json')
                summary['outcomes']['missing'] = 'equal'
                (folder / 'summary.json').write_text(json.dumps(summary))
                with self.assertRaises(Rejected):
                    batch.evaluate(runtime, folder, rows)
            metrics = batch.summarize(rows)
            self.assertEqual(metrics['java_required_unmeasured'], 4)
            for v in metrics['variants'].values():
                self.assertEqual(v['translation'], {'refused': 1, 'not-run': 2})
                self.assertEqual(v['intervention'], {'review': 1, 'unknown': 2})
                self.assertEqual(v['cases'], {'unsupported': 3, 'not-run': 5})
                self.assertEqual(v['executed'], 0)
                self.assertEqual(v['classes'], {'unsupported': 1, 'not-run': 3})

        with patch.object(coverage, 'execute') as execute:
            observed, failures = coverage.compare(None, None, oracles)
        execute.assert_not_called()
        for runtime in batch.RUNTIMES:
            self.assertEqual(observed[runtime], {})
            self.assertEqual(failures[runtime], dict.fromkeys(lab.replay.CASES, ['not-run']))
        coverage.references(rows, [], {})
        self.assertEqual(
            coverage.summarize(rows, failures)['features'],
            {'unsupported': 1, 'not-run': 2, 'unmeasured': 1},
        )

    def test_mixed_comparisons(self):
        rows = batch.inventory(*inventory())
        for row in rows.values():
            if not row['scope']:
                continue
            for runtime in batch.RUNTIMES:
                states = {name: dict(status='equal', differences=[]) for name in row['scope']['cases']}
                if runtime == 'dsl' and 'metadata' in states:
                    states['metadata'] = dict(status='different', differences=['metadata'])
                    states['missing'] = dict(status='not-run', differences=['not-run'])
                row['variants'][runtime] = batch.assessment(dict(version='1.0.0'), None, states)
        summary = batch.summarize(rows)
        self.assertEqual(summary['selected_features_passed'], 3)
        self.assertEqual(summary['full_class_unmeasured'], 4)
        a = summary['variants']['dsl']
        self.assertEqual(a['features']['fetch_metadata'], {'different': 1})
        self.assertEqual(a['translation'], {'generated': 3})
        self.assertEqual(a['cases'], {'equal': 6, 'different': 1, 'not-run': 1})
        self.assertEqual(a['executed'], 7)
        self.assertEqual(a['intervention'], {'none': 2, 'review': 1})
        self.assertEqual(summary['variants']['wasm']['cases'], {'equal': 8})
        self.assertEqual(summary['variants']['wasm']['classes'], {'equal': 3, 'not-run': 1})

    def test_pinned_observations(self):
        with TemporaryDirectory() as temp:
            folder = Path(temp)
            pinned = {
                name: dict(plan=dict(filename='item', size=1) if name != 'missing' else None)
                for name in lab.replay.CASES
            }
            detailed = deepcopy(pinned)
            for name in ('metadata', 'existing', 'missing'):
                detailed[name]['metadata'] = (
                    dict(name='item', size=1) if name != 'missing' else dict(name=None, size=None)
                )
            (folder / 'java.json').write_text(json.dumps(pinned))
            expected = batch.digest(folder / 'java.json')
            with patch.object(batch, 'read', return_value={'hashes': {'java.json': expected}}):

                def save(value):
                    (folder / 'java-observed.json').write_bytes(
                        (json.dumps(value, sort_keys=True, indent=2) + '\n').encode()
                    )

                save(detailed)
                self.assertEqual(batch.oracle(folder), detailed)
                for change in (
                    lambda d: d['existing'].update(plan=None),
                    lambda d: d['missing']['metadata'].update(size=0),
                    lambda d: d['metadata']['metadata'].update(name='different'),
                    lambda d: d.pop('rate-limit'),
                ):
                    item = deepcopy(detailed)
                    change(item)
                    save(item)
                    with self.assertRaisesRegex(Rejected, 'reference_mismatch'):
                        batch.oracle(folder)

    def test_runtime_disagreement(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            target = root / 'converted' / 'retry'
            target.mkdir(parents=True)
            (target / 'plugin.yaml').write_text('{"manifest":{"methods":["check_availability"]}}')
            response = dict(cookie=True, requests=[], error=None, retry_ms=None)
            reference = dict.fromkeys(lab.replay.CASES, response)
            (root / 'java-observed.json').write_text(json.dumps(reference))
            skipped = {'host': 'unsupported', 'crawl': 'unsupported'}
            with patch.object(
                lab, 'invoke', side_effect=[Rejected('runtime_denied'), Rejected('runtime_limit')]
            ):
                failures, negative = lab.compare(root, None, skipped, 'dsl')
            with redirect_stdout(StringIO()), self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
                lab.record(root, [], skipped, failures, negative, 'dsl')
            rows = batch.inventory(*inventory())
            with (
                patch.object(batch, 'oracle', return_value=reference),
                patch.object(
                    batch,
                    'product',
                    side_effect=lambda folder, rt, owner, row: (
                        dict(version='1.0.0', hashes=dict(dsl=batch.digest(target / 'plugin.yaml')))
                        if 'rate-limit' in row['scope']['cases']
                        else None
                    ),
                ),
            ):
                batch.evaluate('dsl', root, rows)
                attempts = batch.read(root / 'attempts.json')
                attempts['rate-limit']['dsl'] = 'a' * 64
                (root / 'attempts.json').write_text(json.dumps(attempts))
                with self.assertRaisesRegex(Rejected, 'executed_artifact_mismatch'):
                    batch.evaluate('dsl', root, rows)
            for row in rows.values():
                if row['scope']:
                    row['variants']['wasm'] = row['variants']['dsl']
            stats = batch.summarize(rows)['variants']['dsl']
            self.assertEqual(stats['executed'], 2)
            self.assertEqual(stats['cases'], {'unsupported': 6, 'different': 2})
            self.assertEqual(failures['rate-limit'], ['runtime_denied'])
            self.assertEqual(failures['after-redirect'], ['runtime_limit'])
            with patch.object(
                lab, 'invoke', side_effect=[Rejected('load_denied'), Rejected('runtime_unsupported')]
            ):
                different, _ = lab.compare(root, None, skipped, 'dsl')
            self.assertEqual(different['rate-limit'], ['unsupported'])
            self.assertEqual(different['after-redirect'], ['runtime_unsupported'])

    def test_mismatched_results(self):
        rows = batch.inventory(*inventory())
        with TemporaryDirectory() as temp:
            root = Path(temp)
            obs = {
                name: dict(requests=[], error=None, retry_ms=None, cookie=True) for name in lab.replay.CASES
            }
            changed = deepcopy(obs)
            changed['rate-limit']['retry_ms'] = 1
            (root / 'java-observed.json').write_text(json.dumps(obs))
            (root / 'observed.json').write_text(json.dumps(changed))
            (root / 'java.json').write_bytes(b'{}')
            with redirect_stdout(StringIO()):
                lab.record(root, [], {}, {}, {}, 'dsl')
            with self.assertRaisesRegex(Rejected, 'reference_mismatch'):
                batch.evaluate('dsl', root, rows)
            with (
                patch.object(batch, 'oracle', return_value=obs),
                self.assertRaisesRegex(Rejected, 'observation_mismatch'),
            ):
                batch.evaluate('dsl', root, rows)
            with self.assertRaisesRegex(Rejected, 'comparison_mismatch'):
                batch.evaluate('wasm', root, rows)
