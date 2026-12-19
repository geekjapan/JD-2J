from contextlib import redirect_stdout
import io
import json
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from compiler import lab
from compiler.lower import Rejected


def oracles():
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
    return oracle


class Outcomes(unittest.TestCase):
    def failed_run(self, folder):
        output = io.StringIO()
        with redirect_stdout(output), self.assertRaisesRegex(Rejected, 'incomplete_comparison'):
            lab.experiment(folder.parent, {}, folder)
        summary = json.loads((folder / 'summary.json').read_bytes())
        self.assertEqual(json.loads(output.getvalue()), summary)
        self.assertEqual(summary['targets'], dict(classes=3, methods=5, cases=8))
        self.assertEqual(summary['outcomes'].keys(), lab.replay.CASES.keys())
        self.assertEqual(sum(summary['counts'].values()), 8)
        self.assertNotIn('sentinel', output.getvalue())
        return summary

    def test_missing_container_runtime(self):
        with (
            TemporaryDirectory() as temp,
            patch.object(lab, 'launch', side_effect=FileNotFoundError('sentinel')),
        ):
            summary = self.failed_run(Path(temp) / 'fresh')
            self.assertEqual(summary['counts']['not-run'], 8)
            self.assertFalse(summary['rejected'])

    def test_oracle_and_translation_exit(self):
        for message in ('', 'sentinel unsupported JVM', 'JD2J_REJECT unsupported syntax at 3:2'):
            translation = message.startswith('JD2J_REJECT')
            with (
                TemporaryDirectory() as temp,
                patch.object(lab, 'launch', side_effect=RuntimeError('sentinel')),
            ):
                folder = Path(temp)
                if message:
                    (folder / 'translation-error').write_bytes(
                        f'decrypter/PinterestComShorturl\r\n{message}\r\n'.encode()
                    )
                summary = self.failed_run(folder)
                self.assertEqual(summary['counts']['not-run'], 5 if translation else 8)
                if translation:
                    self.assertEqual(summary['outcomes']['redirect'], 'unsupported')
                    self.assertEqual(summary['rejected'], dict(crawl='unsupported_syntax at 3:2'))

    def test_observer_failure_preserves_other_cases(self):
        different = dict(
            result=dict(api='1.0', status='ok'),
            cookie=False,
            requests=[],
            follow=True,
            exclusive=False,
            available=False,
        )
        with TemporaryDirectory() as temp:
            folder = Path(temp)
            (folder / 'java-observed.json').write_text(json.dumps(oracles()))
            for job in ('host', 'crawl', 'retry'):
                target = folder / 'converted' / job
                target.mkdir(parents=True)
                (target / 'plugin.yaml').write_text('{"manifest":{"methods":["normalize_url"]}}')
            errors = [
                Rejected('unsupported'),
                subprocess.TimeoutExpired('sentinel', 1),
                b'{"sentinel":true}',
                b'null',
                b'{}',
                b'bad json',
                json.dumps(different).encode(),
                json.dumps(dict(different, cookie=True)).encode(),
            ]
            with (
                patch.object(lab, 'launch'),
                patch.object(lab, 'build', return_value=(None, None)),
                patch.object(lab, 'invoke', side_effect=errors) as observe,
            ):
                summary = self.failed_run(folder)
                self.assertEqual(observe.call_count, 8)
            self.assertEqual(summary['counts'], {'equal': 1, 'different': 6, 'not-run': 0, 'unsupported': 1})
            self.assertEqual(summary['failures']['rate-limit'], ['cookie'])
            self.assertEqual(summary['failures']['existing'], ['runtime_timeout'])
            self.assertEqual(summary['outcomes']['metadata'], 'unsupported')
            for name in ('missing', 'redirect', 'missing-location', 'not-found'):
                self.assertEqual(summary['failures'][name], ['runtime_invalid_output'])
            self.assertEqual(summary['cases'], ['after-redirect'])

    def test_host_outcome_changes(self):
        common = dict(requests=[], follow=False, exclusive=True, normalized='https://files.example/a')
        plan = dict(url='https://files.example/b', filename='a.bin', size=1, transfer_allowed=False)
        success = dict(common, error=None, available='TRUE', plan=plan, retry_ms=None)
        absent = dict(common, error='not-found', plan=None, retry_ms=None)
        later = dict(common, error='temporary', plan=None, retry_ms=0)
        expected = dict(metadata=success, existing=success, missing=absent)
        changed = dict(metadata=absent, existing=later, missing=success)
        failures = lab.differential.compare(expected, changed)
        for case in ('metadata', 'missing'):
            self.assertEqual(failures[case], ['available', 'error', 'plan'])
        self.assertEqual(failures['existing'], ['available', 'error', 'plan', 'retry_ms'])
        changed['metadata']['plan'] = {}
        self.assertEqual(lab.differential.compare(expected, changed)['metadata'], ['unsupported'])

    def test_api_mismatch_never_equal(self):
        for result in ({'status': 'ok'}, {'status': 'ok', 'api': '1.1'}):
            response = dict(
                result=result, cookie=True, requests=[], follow=True, exclusive=False, available=False
            )
            with self.assertRaisesRegex(ValueError, 'invalid result'):
                lab.convert('retry', response)

    def test_replay_differences(self):
        oracle = dict(cookie=True, requests=[], error='temporary', retry_ms=0)
        zero = dict(
            result=dict(api='1.0', status='temporary'),
            cookie=True,
            requests=[],
            follow=True,
            exclusive=False,
            available=False,
        )
        self.assertEqual(lab.convert('retry', zero), oracle)
        with TemporaryDirectory() as temp:
            folder = Path(temp)
            (folder / 'java-observed.json').write_text(json.dumps(dict.fromkeys(lab.replay.CASES, oracle)))
            target = folder / 'converted' / 'retry'
            target.mkdir(parents=True)
            (target / 'plugin.yaml').write_text('{"manifest":{"methods":["check_availability"]}}')
            with (
                patch.object(lab, 'launch'),
                patch.object(lab, 'build', return_value=(None, None)),
                patch.object(
                    lab, 'invoke', side_effect=[Rejected('different_requests'), Rejected('different_cookie')]
                ),
            ):
                summary = self.failed_run(folder)
            self.assertEqual(summary['counts']['different'], 2)
            self.assertEqual(summary['failures']['rate-limit'], ['requests'])
            self.assertEqual(summary['failures']['after-redirect'], ['cookie'])
