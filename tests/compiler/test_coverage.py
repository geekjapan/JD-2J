import json
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from compiler import batch, coverage, lab
from compiler.lower import Rejected
from test_batch import inventory
from test_outcomes import oracles


def examples():
    records = batch.inventory(*inventory())
    for row in records.values():
        if not row['scope']:
            continue
        for runtime in batch.RUNTIMES:
            cases = {name: dict(status='equal', differences=[]) for name in row['scope']['cases']}
            row['variants'][runtime] = batch.assessment({'hashes': {}}, None, cases)
    return records


class Coverage(unittest.TestCase):
    def test_scoped_ledger(self):
        records = examples()
        host = next(k for k, v in lab.ENTRIES.items() if v[0] == 'host')
        refs = [
            dict(source=key, target='jd.http.Browser', kind='call', method=method)
            for key in records
            for method in ('fetch()void', 'fetch()void', 'fetch(int)void')
            if key != 'local.Other' or method == 'fetch()void'
        ]
        with self.assertRaisesRegex(Rejected, 'dependency_mismatch'):
            coverage.references(records, refs, {host: {'jd.http.Other.fetch()void'}})
        coverage.references(records, refs, {host: {'jd.http.Browser.fetch()void'}})
        failures = dict(dsl={}, wasm={})
        counts = coverage.summarize(records, failures)
        self.assertEqual(counts['features'], dict(partial=3, unmeasured=1))
        self.assertEqual(counts['api_classes'], {'JDBrowser': 4})
        self.assertEqual(counts['signatures'], dict(total=2, in_selected_methods=1, outside=1))
        for key in (
            'candidates',
            'classes_with_other_calls',
            'held',
            'java_required_unmeasured',
            'full_class_unmeasured',
        ):
            self.assertEqual(counts[key], 4)
        self.assertEqual(counts['test_gaps']['translation-hold'], 1)
        self.assertIn('not-registered', records['local.Other']['coverage']['gaps'])
        failures['dsl']['missing'] = ['runtime_unsupported']
        failures['wasm']['metadata'] = ['metadata']
        failures['wasm']['existing'] = ['not-run']
        failures['dsl']['rate-limit'] = ['not-run']
        failures['wasm']['redirect'] = ['unsupported']
        stats = coverage.summarize(records, failures)
        self.assertEqual(stats['features'], {'unmeasured': 1, 'unsupported': 1, 'different': 1, 'not-run': 1})
        self.assertEqual(stats['semantic_differences'], 1)
        self.assertEqual(stats['unsupported'], 2)
        self.assertEqual(len(records[host]['coverage']['not_run']), 1)
        self.assertEqual(stats['not_run'], 2)
        failures['dsl']['rate-limit'] = ['runtime_unavailable']
        stats = coverage.summarize(records, failures)
        self.assertEqual(stats['features']['error'], 1)
        self.assertEqual(stats['execution_errors'], 1)
        self.assertEqual(stats['unsupported'], 2)
        records[host]['variants']['dsl']['cases']['existing']['status'] = 'unexpected'
        with self.assertRaisesRegex(Rejected, 'comparison_mismatch'):
            coverage.summarize(records, failures)
        records[host]['variants']['dsl']['cases'].pop('existing')
        with self.assertRaisesRegex(Rejected, 'comparison_mismatch'):
            coverage.summarize(records, failures)

    def test_selected_signatures(self):
        with TemporaryDirectory() as tmp:
            base = Path(tmp) / 'batch'
            records = examples()
            for runtime in batch.RUNTIMES:
                for owner, (job, names) in lab.ENTRIES.items():
                    folder = base.with_name('batch-' + runtime)
                    p = folder / 'converted' / job / 'analysis.json'
                    p.parent.mkdir(parents=True)
                    f = folder / Path(*owner.split('.')[-2:]).with_suffix('.typed')
                    f.parent.mkdir(parents=True, exist_ok=True)
                    deps = ['p.field', 'p.member()int']
                    methods = [dict(name=n, at=1, signature=n, dependencies=deps) for n in names]
                    entries = [[n, [], [], 1, n, deps] for n in names]
                    tree = ['typed/1', 'r1', owner, records[owner]['source']['sha256'], entries]
                    p.write_text(json.dumps(dict(methods=methods)))
                    f.write_text(json.dumps(tree))
                    records[owner]['variants'][runtime]['artifact']['hashes']['typed'] = batch.digest(f)
            self.assertEqual(
                coverage.selected_calls(base, records), {k: {'p.member()int'} for k in lab.ENTRIES}
            )
            deps.append('p.other()int')
            p.write_text(json.dumps(dict(methods=methods)))
            with self.assertRaisesRegex(Rejected, 'dependency_mismatch'):
                coverage.selected_calls(base, records)
            f.write_text(json.dumps(tree))
            with self.assertRaisesRegex(Rejected, 'dependency_mismatch'):
                coverage.selected_calls(base, records)
            for rt in batch.RUNTIMES:
                directory = base.with_name('batch-' + rt)
                (directory / f.relative_to(folder)).write_bytes(f.read_bytes())
                (directory / p.relative_to(folder)).write_bytes(p.read_bytes())
            with self.assertRaisesRegex(Rejected, 'dependency_mismatch'):
                coverage.selected_calls(base, records)

    def test_no_implicit_transfer(self):
        for name, case in lab.replay.CASES.items():
            req = coverage.check(case, 'https://files.example/base')
            self.assertEqual(req['url'], lab.fixture_url(case))
            self.assertEqual(req['replay'], lab.exchanges(case))
            if case['job'] == 'host':
                self.assertEqual(req['file']['object'] == '', name == 'missing')
                self.assertEqual(req['file'].get('previous_size'), case.get('size'))
                self.assertNotIn(None, req['file'].values())
        with patch('compiler.coverage.subprocess.run') as call:
            call.return_value = subprocess.CompletedProcess([], 0, b'{"transfer_allowed":true,"replay":true}')
            self.assertEqual(coverage.execute('inspector', 'dsl', req), {'fault': 'runtime_unsafe_result'})
            self.assertEqual(call.call_args.kwargs['env']['PATH'], '')
            call.return_value = subprocess.CompletedProcess([], 1, b'', b'unsupported\n')
            self.assertEqual(coverage.execute('inspector', 'dsl', req), {'fault': 'runtime_unsupported'})
            call.return_value = subprocess.CompletedProcess([], 2, b'', b'crash')
            self.assertEqual(coverage.execute('inspector', 'wasm', req), {'fault': 'runtime_exit'})

    def test_unsafe_output_stops_both_runtimes(self):
        proc = subprocess.CompletedProcess
        oracle = oracles()
        for unsafe in (
            proc([], 1, b'{"transfer_allowed":true}', b'sentinel'),
            proc([], 0, b'{"replay":false}'),
            proc([], 0, b'{"result":{"plan":{}}}'),
            proc([], 0, b'{"result":{"api":1,"api":2},"replay":false}'),
            proc([], 0, b'{"transfer_allowed":true,"transfer_allowed":false,"replay":true}'),
            subprocess.TimeoutExpired('sentinel', 15, output=b'{"replay":false}'),
            subprocess.TimeoutExpired('sentinel', 15, output=b'{"transfer_allowed":true,'),
            proc([], 1, b'{"replay":false,', b'sentinel'),
            proc([], 0, b'{"result":{"plan":'),
            proc([], 0, b'{"transfer_allowed":false,"replay":true}{"replay":false}'),
            proc([], 0, b'{"transfer_allowed":false}'),
            proc([], 0, b'null'),
            proc([], 0, b'not JSON'),
            proc([], 0, b'{"transfer_allowed":false,"replay":true,"result":NaN}'),
            proc([], 1, b'{"transfer_allowed":false,"replay":true,"result":-Infinity}', b'sentinel'),
            subprocess.TimeoutExpired(
                'sentinel', 15, output=b'{"transfer_allowed":false,"replay":true,"result":Infinity}'
            ),
        ):
            with (
                self.subTest(unsafe=unsafe),
                patch('compiler.coverage.subprocess.run', side_effect=[unsafe]) as run,
            ):
                observed, failures = coverage.compare(
                    'inspector', 'https://files.example/b', dict.fromkeys(batch.RUNTIMES, oracle)
                )
                self.assertEqual(run.call_count, 1)
                self.assertEqual(observed['wasm'], {})
                self.assertEqual(
                    failures['dsl'],
                    dict.fromkeys(oracle, ['not-run']) | {'metadata': ['runtime_unsafe_result']},
                )
                self.assertEqual(failures['wasm'], dict.fromkeys(oracle, ['not-run']))

    def test_translated_errors_reach_ledger(self):
        proc = subprocess.CompletedProcess
        attempts = [
            FileNotFoundError('sentinel'),
            subprocess.TimeoutExpired('sentinel', 15),
            proc([], 2, b'', b'load_unsupported'),
            proc([], 1, b'', b'sentinel'),
            proc([], 0, b'not json'),
            proc([], 0, b'null'),
            proc([], 1, b'', b'load_denied'),
            proc([], 1, b'', b'runtime_limit'),
        ]
        with self.assertRaisesRegex(ValueError, 'duplicate'):
            lab.read_observation(b'{"cookie":false,"cookie":true}')
        records = examples()
        with TemporaryDirectory() as temp:
            folder = Path(temp)
            (folder / 'java-observed.json').write_text(json.dumps(oracles()))
            for job in ('host', 'crawl', 'retry'):
                target = folder / 'converted' / job
                target.mkdir(parents=True)
                (target / 'plugin.yaml').write_text('{"manifest":{"methods":["check_availability"]}}')
            with patch('compiler.driver.subprocess.run', side_effect=attempts):
                failures, _ = lab.compare(folder, 'compat', {}, 'dsl')
            self.assertNotIn('sentinel', (folder / 'observed.json').read_text())
        self.assertEqual(
            failures,
            {
                'metadata': ['not-started'],
                'existing': ['runtime_timeout'],
                'missing': ['runtime_exit'],
                'redirect': ['runtime_exit'],
                'missing-location': ['runtime_invalid_output'],
                'not-found': ['runtime_invalid_output'],
                'rate-limit': ['unsupported'],
                'after-redirect': ['runtime_limit'],
            },
        )
        for row in records.values():
            if row['scope']:
                for name, trial in row['variants']['dsl']['cases'].items():
                    trial.update(status=lab.case_status(failures[name]), differences=failures[name])
        coverage.references(records, [], {})
        stats = coverage.summarize(records, dict(dsl={}, wasm={}))
        self.assertEqual(stats['execution_errors'], 3)
        self.assertEqual(stats['semantic_differences'], 0)
        self.assertEqual(stats['not_run'], 1)
        self.assertEqual(stats['unsupported'], 1)
        self.assertEqual(lab.case_status(failures['metadata']), 'not-run')

    def test_case_failures_are_preserved(self):
        oracle = oracles()
        ok = dict(
            result=dict(api='1.0', status='ok'),
            requests=[],
            cookie=True,
            follow=True,
            exclusive=False,
            available=True,
            transfer_allowed=False,
            replay=True,
        )
        proc = subprocess.CompletedProcess
        with patch('compiler.coverage.subprocess.run') as run:
            for change in (dict(available=False), dict(follow=False), dict(exclusive=True)):
                run.return_value = proc([], 0, json.dumps(dict(ok, **change)).encode())
                self.assertEqual(
                    coverage.execute('inspector', 'dsl', {'method': 'check_availability'}),
                    {'fault': 'runtime_invalid_output'},
                )
        attempts = [
            OSError('sentinel'),
            subprocess.TimeoutExpired('sentinel', 15),
            proc([], 2, b'', b'sentinel'),
            proc([], 1, b'', b'different_requests\n'),
            proc([], 1, b'', b'different_cookie\n'),
            proc([], 0, b''),
            proc([], 0, b'{"transfer_allowed":false,"replay":true,"result":null}'),
            proc([], 0, json.dumps(ok).encode()),
            proc([], 0, json.dumps(dict(ok, transfer_allowed=True)).encode()),
        ]
        with patch('compiler.coverage.subprocess.run', side_effect=attempts) as run:
            observed, failures = coverage.compare(
                'inspector', 'https://files.example/b', dict.fromkeys(batch.RUNTIMES, oracle)
            )
        self.assertEqual(run.call_count, 9)
        self.assertNotIn('sentinel', json.dumps(observed))
        self.assertEqual(observed['dsl']['after-redirect'], oracle['after-redirect'])
        self.assertEqual(
            failures['dsl'],
            {
                'metadata': ['not-started'],
                'existing': ['runtime_timeout'],
                'missing': ['runtime_exit'],
                'redirect': ['requests'],
                'missing-location': ['cookie'],
                'not-found': ['runtime_invalid_output'],
                'rate-limit': ['runtime_invalid_output'],
            },
        )
        self.assertEqual(
            failures['wasm'], dict.fromkeys(oracle, ['not-run']) | {'metadata': ['runtime_unsafe_result']}
        )
        records = examples()
        coverage.references(records, [], {})
        stats = coverage.summarize(records, failures)
        self.assertEqual(stats['execution_errors'], 3)
        self.assertEqual(stats['not_run'], 3)
        self.assertEqual(stats['semantic_differences'], 1)
        self.assertEqual(stats['features']['partial'], 0)

    def test_cli_errors_hide_private_paths(self):
        with TemporaryDirectory() as tmp:
            base = Path(tmp).resolve() / 'sentinel'
            for exists, reason in [(False, b'invalid_coverage_input'), (True, b'private_inputs_required')]:
                if exists:
                    base.mkdir()
                run = subprocess.run(
                    [sys.executable, '-m', 'compiler.coverage', *([str(base)] * 8), '--digest', '0' * 64],
                    cwd=coverage.ROOT,
                    capture_output=True,
                    timeout=20,
                )
                self.assertEqual(run.returncode, 1)
                self.assertEqual(run.stdout, b'')
                self.assertEqual(run.stderr.strip(), reason)

    def test_nested_evidence_links(self):
        with TemporaryDirectory() as tmp:
            cache = Path(tmp).resolve()
            folder = cache / 'batch'
            part = folder / 'converted'
            part.mkdir(parents=True, mode=0o700)
            evidence = part / 'item.typed'
            evidence.write_bytes(b'known')
            if sys.platform != 'win32':
                folder.chmod(0o700)
                coverage.private_input(cache, folder, tree=True)
                (part / 'analysis.json').symlink_to(evidence)
                with self.assertRaisesRegex(Rejected, 'private_inputs_required'):
                    coverage.private_input(cache, folder, tree=True)
                (part / 'analysis.json').unlink()
            (cache / 'alias').hardlink_to(evidence)
            with self.assertRaisesRegex(Rejected, 'private_inputs_required'):
                coverage.private_input(cache, folder, tree=True)

    def test_private_run_only(self):
        with TemporaryDirectory() as tmp:
            base = Path(tmp).resolve()
            target = base / 'private.json'
            target.write_bytes(b'previous')
            with self.assertRaisesRegex(Rejected, 'private_inputs_required'):
                coverage.run(base, base, base, base, base, base, '', base, target)
            self.assertEqual(target.read_bytes(), b'previous')
            with (
                patch.object(coverage, 'ROOT', base / 'checkout'),
                patch.object(batch, 'digest') as digest,
                self.assertRaisesRegex(Rejected, 'private_inputs_required'),
            ):
                coverage.run(base, base, base, base, base, target, '', base, base / 'output')
            digest.assert_not_called()
