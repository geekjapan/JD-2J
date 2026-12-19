import json
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from compiler import batch, coverage, lab
from compiler.lower import Rejected
from test_batch import inventory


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

    def test_no_implicit_transfer(self):
        for name, case in lab.replay.CASES.items():
            req = coverage.check(case, 'https://files.example/base')
            self.assertEqual(req['url'], lab.fixture_url(case))
            self.assertEqual(req['replay'], lab.exchanges(case))
            if case['job'] == 'host':
                self.assertEqual(req['file']['object'] == '', name == 'missing')
        with patch('compiler.coverage.subprocess.run') as call:
            call.return_value = subprocess.CompletedProcess([], 0, b'{"transfer_allowed":true,"replay":true}')
            self.assertEqual(coverage.execute('inspector', 'dsl', req), {'fault': 'runtime_unsafe_result'})
            self.assertEqual(call.call_args.kwargs['env']['PATH'], '')
            call.return_value = subprocess.CompletedProcess([], 1, b'', b'unsupported\n')
            self.assertEqual(coverage.execute('inspector', 'dsl', req), {'fault': 'runtime_unsupported'})
            call.return_value = subprocess.CompletedProcess([], 2, b'', b'crash')
            self.assertEqual(coverage.execute('inspector', 'wasm', req), {'fault': 'runtime_exit'})

    def test_case_failures_are_preserved(self):
        oracle = {}
        for name, case in lab.replay.CASES.items():
            row = oracle[name] = dict(requests=[], error=None, retry_ms=None)
            if case['job'] == 'host':
                row.update(
                    normalized='https://files.example/a',
                    metadata=dict(name='a', size=1),
                    follow=True,
                    exclusive=True,
                    plan=None,
                )
            else:
                row['cookie'] = True
                if case['job'] == 'crawl':
                    row.update(links=[], follow=False)
        ok = dict(
            result=dict(api='1.0', status='ok'),
            requests=[],
            cookie=True,
            follow=True,
            exclusive=False,
            available=False,
            transfer_allowed=False,
            replay=True,
        )
        proc = subprocess.CompletedProcess
        attempts = [
            OSError('sentinel'),
            subprocess.TimeoutExpired('sentinel', 15),
            proc([], 2, b'', b'sentinel'),
            proc([], 1, b'', b'different_requests\n'),
            proc([], 1, b'', b'different_cookie\n'),
            proc([], 0, b'not JSON'),
            proc([], 0, b'null'),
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

    def test_private_run_only(self):
        with TemporaryDirectory() as tmp:
            base = Path(tmp).resolve()
            target = base / 'private.json'
            target.write_bytes(b'previous')
            with self.assertRaisesRegex(Rejected, 'private_inputs_required'):
                coverage.run(base, base, base, base, base, base, '', base, target)
            self.assertEqual(target.read_bytes(), b'previous')
