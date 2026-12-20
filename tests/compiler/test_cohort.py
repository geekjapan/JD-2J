from copy import deepcopy
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from compiler import cohort, dashboard, feature
from compiler.lower import Rejected


def sample():
    entries, records, proofs = [], {}, {}
    names = ['getURLTitle'] * 5 + ['decryptIt', 'getFileTitle', 'isOffline', 'isSelfhosted', 'getFileTitle']
    for n, entry in enumerate(names):
        host = n < 5
        owner = 'jd.plugins.' + ('hoster' if host else 'decrypter') + '.Sample' + str(n)
        path = 'src/' + owner.replace('.', '/') + '.java'
        digest = f'{n:064x}'
        proofs[path] = dict(
            sha256=digest,
            revision=54386,
            review=dict(translation='HOLD'),
            redistribution='HOLD',
            markers=['GPL-3.0-or-later'],
            claims=['synthetic test'],
        )
        records[owner] = dict(
            rank=n + 1,
            kind='HostPlugin' if host else 'DecrypterPlugin',
            level='L1',
            rights=dict(decision='needs-method-review'),
            source=dict(sha256=digest),
            scope=None,
            api_surface=[],
            parent_calls=[],
            domains=['fixture.invalid'],
        )
        cases = [
            dict(
                url='https://fixture.invalid/page'
                if entry in feature.PAGE
                else f'https://fixture.invalid/t{j}',
                page=dict(body='<p>test</p>', code=j) if entry in feature.PAGE else None,
                args=['title'] if host else [],
            )
            for j in (200, 404)
        ]
        entries.append(
            dict(
                owner=owner,
                kind='hoster' if host else 'crawler',
                entry=entry,
                cases=cases,
                sha256=digest,
                approval='local-only',
                origins=['https://fixture.invalid'],
                patterns=[],
                registered=None,
            )
        )
    study = dict(
        schema='comparison/1',
        purpose='isolated-methods',
        revision=54386,
        redistribution='HOLD',
        entries=entries,
    )
    return study, records, proofs


class Cohort(unittest.TestCase):
    def test_scope(self):
        self.assertEqual(len(cohort.check_scope(*sample(), 'L1')), 10)
        for edit in (
            'missing',
            'duplicate',
            'mismatch',
            'reuse',
            'scope',
            'hold',
            'url',
            'approval',
            'rights',
            'body',
        ):
            plan, records, rights = sample()
            rows = plan['entries']
            first = rows[0]
            if edit == 'missing':
                rows.pop()
            if edit == 'duplicate':
                rows[1] = first
            if edit == 'mismatch':
                first['sha256'] = 'f' * 64
            if edit == 'hold':
                records[first['owner']]['rights']['decision'] = 'rights-hold'
            if edit == 'reuse':
                first['cases'][1] = first['cases'][0]
            if edit == 'scope':
                records[first['owner']]['scope'] = {'methods': ['prior']}
            if edit == 'url':
                first['cases'][0]['url'] = 'https://fixture.invalid/data?key=secret'
            if edit == 'approval':
                first['approval'] = 'pending'
            if edit == 'rights':
                next(iter(rights.values()))['markers'] = []
            if edit == 'body':
                rows[-2]['cases'][0]['page']['body'] = 'x' * 65537
            with self.subTest(edit=edit), self.assertRaises(Rejected):
                cohort.check_scope(plan, records, rights, 'L1')

    def test_pin_before_execution(self):
        with TemporaryDirectory() as tmp, patch('compiler.cohort.launch') as launch:
            root = Path(tmp).resolve()
            path = root / 'study'
            path.write_text('{}')
            with (
                patch('compiler.cohort.survey.private_output'),
                patch('compiler.cohort.coverage.private_input'),
            ):
                for key in [
                    cohort.batch.digest(path),
                    cohort.batch.read(cohort.batch.DATA / 'studies.json')['L1'],
                ]:
                    with self.assertRaisesRegex(Rejected, 'unapproved_study|changed_review'):
                        cohort.run(root, root, root, root, root, path, key, root / 'new', 'L1')
            launch.assert_not_called()

    def test_response_binding(self):
        case = dict(url='https://fixture.invalid/page', page=dict(code=404, body='absent'))
        saved = dict(code=404, sha256=cohort.sha256(b'absent').hexdigest())
        self.assertEqual(cohort.restore(case, [saved]), [dict(url=case['url'], **case['page'])])
        for responses in ([], [saved, saved], [dict(saved, code=200)], [dict(saved, sha256='f' * 64)]):
            self.assertRaises(Rejected, cohort.restore, case, responses)
        self.assertRaises(Rejected, cohort.restore, dict(page=None), [saved])

    def test_outputs(self):
        raw = dict(
            result=dict(api='1.0', status='ok'),
            follow=False,
            exclusive=False,
            cookie=False,
            available=False,
            scalar=dict(kind='null', value=''),
            requests=[],
        )
        out = cohort.projection('getURLTitle', {}, deepcopy(raw))
        self.assertEqual(out, dict(requests=[], scalar=dict(kind='null', value='')))
        raw['result']['plan'] = {'url': 'https://fixture.invalid/unsafe'}
        self.assertRaises(Rejected, cohort.projection, 'getURLTitle', {}, raw)
        self.assertFalse(cohort.same(dict(value=False), dict(value=0)))
        self.assertFalse(cohort.same(None, None))

    def test_dashboard_and_failures(self):
        plan, records, _ = sample()
        reference = dict(requests=[], scalar=dict(kind='text', value='private-detail'))
        detail = dict(
            conversion='generated',
            java=[reference] * 2,
            variants={
                rt: [dict(status='equal', result=reference) for _ in range(2)] for rt in ['dsl', 'wasm']
            },
        )
        results = {i['owner']: deepcopy(detail) for i in plan['entries']}
        self.assertEqual(cohort.finalize(plan, results)['verified'], 10)
        row = next(iter(results.values()))
        wrong = row['variants']['wasm'][0]
        wrong['result'] = {'requests': []}
        self.assertRaisesRegex(Rejected, 'invalid_success', cohort.finalize, plan, results)
        for state in ('different', 'not-run', 'execution-error:unavailable'):
            wrong['status'] = state
            self.assertEqual(cohort.finalize(plan, results)['verified'], 9)
        records['<script>injection</script>'] = dict(next(iter(records.values())), rank=11)
        html = dashboard.render(records, plan['entries'], results)
        self.assertIn('9 / 11', html)
        self.assertIn('Content-Security-Policy', html)
        self.assertNotIn('private-detail', html)
        self.assertNotIn('<script>injection', html)
        row['variants']['dsl'].pop()
        self.assertRaisesRegex(Rejected, 'missing_outcome', cohort.finalize, plan, results)
        del row['variants']['wasm']
        self.assertRaisesRegex(Rejected, 'missing_runtime', cohort.finalize, plan, results)
