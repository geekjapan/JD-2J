from copy import deepcopy
import json
from pathlib import Path
from subprocess import CompletedProcess, TimeoutExpired
from http.server import HTTPServer
import socket
from threading import Event, Thread
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from compiler import cohort, dashboard, feature
from compiler.lower import Rejected
from tools.m0.lab import features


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
    def test_inherited_scope(self):
        plan, rows, rights = sample()
        item = plan['entries'][7]
        owner = item['owner']
        parent = plan['entries'][8]
        declaration = dict(owner=parent['owner'], sha256=parent['sha256'], entry='label',
                           signature='(jd.http.Browser)java.lang.String', position='4:5')
        cases = [dict(url='https://fixture.invalid/page', args=[], page=dict(code=200, body=body))
                 for body in ('number=1', 'number=2', 'Number=3', 'empty', 'number=')]
        item.update(entry=feature.CAPTURE, declaration=declaration, patterns=[['number=([0-9])', 34]], cases=cases)
        plan['entries'] = [item]
        row = rows[owner]
        row.update(parents=[parent['owner']], unresolved=[])
        approved = cohort.check_scope(plan, rows, rights, cohort.INHERITED)
        self.assertEqual(approved[owner]['sha256'], parent['sha256'])
        self.assertEqual(approved[owner]['file'], 'src/' + parent['owner'].replace('.', '/') + '.java')
        for target, field, value in (
            (row, 'parents', [owner, parent['owner']]), (row, 'unresolved', ['unknown']),
            (declaration, 'signature', '()java.lang.String'), (declaration, 'position', '0:3'),
            (declaration, 'sha256', item['sha256']), (item, 'sha256', parent['sha256']),
            (item, 'patterns', [['number=([0-9])', 0]]), (cases[0]['page'], 'code', 404),
        ):
            with patch.dict(target, {field: value}), self.assertRaises(Rejected):
                cohort.check_scope(plan, rows, rights, cohort.INHERITED)
        for name in (owner, parent['owner']):
            with patch.dict(rights['src/' + name.replace('.', '/') + '.java'], markers=[]), self.assertRaisesRegex(
                Rejected, 'license_restriction'
            ):
                cohort.check_scope(plan, rows, rights, cohort.INHERITED)
        receipt = features.receipt(item, cases[0], {})
        with patch.dict(declaration, entry='other'):
            self.assertNotEqual(receipt, features.receipt(item, cases[0], {}))
        with self.assertRaises(Rejected):
            cohort.check_scope(plan, rows, rights, 'L1')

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

    def test_identifier_scope(self):
        plan, records, rights = sample()
        first = plan['entries'][0]
        plan['entries'] = [first]
        owner = first['owner']
        records[owner]['level'] = 'L2'
        first['entry'] = 'getFID'
        for case in first['cases']:
            case['args'] = []
        self.assertIn(owner, cohort.check_scope(plan, records, rights, 'L2', prior_l2={'other'}))
        with self.assertRaises(Rejected):
            cohort.check_scope(plan, records, rights, 'L2', prior_l2={owner})
        for change in (dict(entry='getURLTitle'), dict(position='2:1'), dict(signature='()void')):
            with self.subTest(change=change), self.assertRaises(Rejected):
                changed = dict(plan, entries=[dict(first, **change)])
                cohort.check_scope(changed, records, rights, 'L2', prior_l2={'other'})
        for level in ('L3', 'L4'):
            records[owner]['level'] = level
            self.assertIn(owner, cohort.check_scope(plan, records, rights, level))
            with self.assertRaises(Rejected):
                cohort.check_scope(plan, records, rights, 'L4' if level == 'L3' else 'L3')
            with self.assertRaises(Rejected):
                cohort.check_scope(plan, records, rights, level, prior_l2={'other'})
            other = dict(first, entry='getURLTitle', cases=[dict(c, args=['id']) for c in first['cases']])
            with self.assertRaises(Rejected):
                cohort.check_scope(dict(plan, entries=[other]), records, rights, level)
        records[owner]['level'] = 'L5'
        with self.assertRaises(Rejected):
            cohort.check_scope(plan, records, rights, 'L5')

    def test_end_anchor_scope(self):
        plan, records, rights = sample()
        item = plan['entries'][0]
        owner = item['owner']
        cases = [
            dict(url='https://fixture.invalid/' + path, args=[], page=None)
            for path in ('u/1', 'u/23', 'u/1/extra', 'other')
        ]
        item.update(entry='getFID', patterns=[['/u/([0-9]+)$', 34]], cases=cases)

        def check(key='end-anchors', **changes):
            return cohort.check_scope(dict(plan, entries=[dict(item, **changes)]), records, rights, key)

        for level in ('L2', 'L3', 'L4'):
            records[owner]['level'] = level
            self.assertIn(owner, check())
            with self.assertRaises(Rejected):
                check(level)
        for change in (
            dict(entry='getURLTitle'), dict(kind='crawler'), dict(registered=item['patterns'][0]),
            dict(patterns=[]), dict(patterns=[[r'/u/([0-9]+)\$', 34]]), dict(cases=cases[:-1]),
            dict(cases=cases[::-1]),
        ):
            with self.subTest(change=change), self.assertRaises(Rejected):
                check(**change)
        for invalid in (' ', '\n', '\r', '\u0085', '\u2028', '\u2029', '?q=1', '#x'):
            with self.subTest(invalid=invalid), self.assertRaises(Rejected):
                check(cases=[*cases[:-1], dict(cases[-1], url=cases[-1]['url'] + invalid)])
        for level in ('L1', 'L5'):
            records[owner]['level'] = level
            with self.assertRaises(Rejected):
                check()

    def test_end_anchor_references(self):
        item = sample()[0]['entries'][0]
        item.update(entry='getFID', patterns=[['/u/([0-9]+)$', 34]])
        for suffix, other in (('1x', 'other'), ('12', 'other'), ('1x', '3'), ('12', '3')):
            with self.subTest(suffix=suffix, other=other), TemporaryDirectory() as tmp:
                folder = Path(tmp)
                cases, java = [], []
                for i, path in enumerate(('1', '23', suffix, other)):
                    case = dict(url='https://fixture.invalid/u/' + path, args=[], page=None)
                    scalar = dict(kind='text', value=path) if path.isdigit() else dict(kind='null', value='')
                    event = dict(requests=[], scalar=scalar)
                    raw = dict(event, responses=[])
                    raw['receipt'] = features.receipt(item, case, raw)
                    (folder / f'{i}.json').write_text(json.dumps(raw))
                    cases.append(case)
                    java.append(event)
                item['cases'] = cases
                trials = [dict(status='equal', result=event) for event in java]
                result = dict(conversion='generated', java=java, variants=dict(dsl=trials, wasm=trials))
                args = dict(entries=[item]), {item['owner']: result}
                if (suffix, other) == ('1x', 'other'):
                    self.assertEqual(cohort.read_references(item, folder)[0], java)
                    self.assertEqual(cohort.finalize(*args)['verified'], 1)
                else:
                    self.assertRaisesRegex(Rejected, 'invalid_anchor_cases', cohort.read_references, item, folder)
                    self.assertRaisesRegex(Rejected, 'invalid_anchor_cases', cohort.finalize, *args)

    def test_resume_policy_scope(self):
        self.check_account_scope('isResumeable', 'resume-policy', '/resume', ('L2', 'L4'))

    def test_chunk_policy_scope(self):
        self.check_account_scope('getMaxChunks', 'chunk-policy', '/chunks', ('L2', 'L3', 'L4'))

    def check_account_scope(self, entry, study, path, levels):
        plan, records, rights = sample()
        item = plan['entries'][0]
        owner = item['owner']
        cases = [
            dict(url='https://fixture.invalid' + path, args=[mode], page=None)
            for mode in ('GUEST', 'FREE', 'PREMIUM', 'LIFETIME')
        ]
        item.update(entry=entry, cases=cases)

        def check(key=study, **changes):
            return cohort.check_scope(dict(plan, entries=[dict(item, **changes)]), records, rights, key)

        for level in levels:
            records[owner]['level'] = level
            self.assertIn(owner, check())
            for key in {'L2', 'L3', 'L4', 'crawler-status', 'end-anchors', 'resume-policy', 'chunk-policy'} - {study}:
                with self.assertRaises(Rejected):
                    check(key)
        for change in (
            dict(entry='getFID'), dict(kind='crawler'), dict(origins=['https://other.invalid']),
            dict(registered=['a', 0]), dict(patterns=[['x', 0]]), dict(cases=cases[::-1]),
            dict(cases=cases[:3]), dict(cases=cases * 2), dict(cases=[cases[1], *cases[1:]]),
        ):
            with self.subTest(change=change), self.assertRaises(Rejected):
                check(**change)
        for bad in (
            dict(args=['OTHER']), dict(args=[None]), dict(args=['']), dict(args=['FREE', 'extra']),
            dict(url='https://fixture.invalid/elsewhere'), dict(page=dict(code=200, body='other')),
        ):
            with self.subTest(bad=bad), self.assertRaises(Rejected):
                check(cases=[dict(cases[0], **bad), *cases[1:]])
        for level in {'L1', 'L2', 'L3', 'L4', 'L5'} - set(levels):
            records[owner]['level'] = level
            with self.assertRaises(Rejected):
                check()

    def test_resume_policy_receipts(self):
        item = dict(entry='isResumeable', owner='test', cases=[1, 2, 3, 4])
        values = [
            dict(requests=[], scalar=dict(kind='bool', value=v))
            for v in ('false', 'false', 'true', 'true')
        ]
        trials = [dict(status='equal', result=v) for v in values]
        record = dict(conversion='generated', java=values, responses=[[], [], [], []],
                      variants=dict(dsl=trials, wasm=trials))
        args = dict(entries=[item]), dict(test=record)
        self.assertEqual(cohort.finalize(*args)['verified'], 1)
        for bad in (
            dict(requests=[['GET', '/page', False]]), dict(scalar=dict(kind='text', value='true')),
            dict(scalar=dict(kind='bool', value=True)), dict(scalar=dict(kind='null', value='')),
        ):
            with patch.dict(values[0], **bad), self.assertRaisesRegex(Rejected, 'invalid_resume_cases'):
                cohort.finalize(*args)
        for bad in (dict(java=[values[1]] * 4), dict(responses=[[], [], [], [{}]])):
            with patch.dict(record, **bad), self.assertRaisesRegex(Rejected, 'invalid_resume_cases'):
                cohort.finalize(*args)

    def test_chunk_policy_receipts(self):
        item = dict(entry='getMaxChunks', owner='test', cases=[1, 2, 3, 4])
        values = [dict(requests=[], scalar=dict(kind='i32', value=v)) for v in ('-2147483648', '0', '1', '2147483647')]
        trials = [dict(status='equal', result=v) for v in values]
        result = dict(conversion='generated', java=values, responses=[[], [], [], []],
                      variants=dict(dsl=trials, wasm=trials))
        args = dict(entries=[item]), dict(test=result)
        self.assertEqual(cohort.finalize(*args)['verified'], 1)
        self.assertFalse(cohort.valid_reference('isResumeable', values[0]))
        self.assertFalse(cohort.valid_reference('getFID', values[0]))
        for value in ('-2147483649', '2147483648', '-0', '01', '1\n', '１２', '+1', '2.0', '', '9' * 5000, 1, True):
            with self.subTest(value=str(value)[:16]), patch.dict(values[0]['scalar'], value=value):
                self.assertRaisesRegex(Rejected, 'invalid_chunk_cases', cohort.finalize, *args)
        for change in (
            dict(requests=[['GET', '/page', False]]), dict(scalar=dict(kind='text', value='1')),
            dict(scalar=dict(kind='bool', value='true')), dict(scalar=dict(kind='null', value='')),
        ):
            with patch.dict(values[0], **change), self.assertRaisesRegex(Rejected, 'invalid_chunk_cases'):
                cohort.finalize(*args)
        for bad in (dict(java=[values[0]] * 4), dict(responses=[[], [], [], [{}]])):
            with patch.dict(result, **bad), self.assertRaisesRegex(Rejected, 'invalid_chunk_cases'):
                cohort.finalize(*args)

    def test_crawler_status_scope(self):
        plan, records, rights = sample()
        item = next(e for e in plan['entries'] if e['entry'] == 'isOffline')
        first = item['cases'][0]
        cases = [dict(first, page=dict(first['page'], code=n)) for n in (200, 403, 404, 410, 502)]
        owner = item['owner']

        def check(**changes):
            selected = dict(plan, entries=[dict(item, **changes)])
            return cohort.check_scope(selected, records, rights, 'crawler-status')

        for level in ('L1', 'L2', 'L4'):
            records[owner]['level'] = level
            self.assertIn(owner, check(cases=cases))
        for change in (
            dict(entry='isSelfhosted'), dict(kind='hoster'), dict(origins=['https://alternate.invalid']),
            dict(patterns=[['test', 0]]), dict(registered=['test', 0]),
        ):
            with self.subTest(change=change), self.assertRaises(Rejected):
                check(cases=cases, **change)
        other_body = dict(first, page=dict(first['page'], body='other'))
        for invalid in (cases[:-1], cases[::-1], cases + [first], [other_body, *cases[1:]]):
            with self.assertRaises(Rejected):
                check(cases=invalid)
        for code in (403.0, 301, 401, 429, 500):
            with self.subTest(code=code), self.assertRaises(Rejected):
                check(cases=[first, dict(first, page=dict(first['page'], code=code)), *cases[2:]])
        with self.assertRaises(Rejected):
            cohort.validate_case(item, cases[1])
        records[owner]['level'] = 'L3'
        with self.assertRaises(Rejected):
            check(cases=cases)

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

    def test_identifier_pin_cannot_replace_another_review(self):
        with (
            TemporaryDirectory() as tmp,
            patch('compiler.cohort.survey.private_output'),
            patch('compiler.cohort.coverage.private_input'),
            patch('compiler.cohort.launch') as launch,
        ):
            root = Path(tmp).resolve()
            study = root / 'identifiers'
            study.write_bytes(b'{"entries":[]}')
            digest = cohort.batch.digest(study)
            pins = {
                'entries': 'a' * 64, 'L2': 'b' * 64, 'L2-identifiers': digest,
                'crawler-status': 'c' * 64, 'end-anchors': 'd' * 64,
            }
            args = root, root, root, root, root, study, digest, root / 'new'
            with patch.object(cohort.batch, 'read', return_value=pins):
                for key in pins:
                    with self.subTest(key=key), self.assertRaises(Rejected):
                        cohort.run(*args, key)
                with self.assertRaisesRegex(Rejected, 'changed_review'):
                    cohort.run(*args, 'L2', prior_l2=study)
            launch.assert_not_called()

    def test_higher_levels_have_separate_pins(self):
        with (
            TemporaryDirectory() as tmp,
            patch('compiler.cohort.survey.private_output'),
            patch('compiler.cohort.coverage.private_input'),
            patch('compiler.cohort.survey.inspect') as inspect,
            patch('compiler.cohort.launch') as launch,
        ):
            root = Path(tmp).resolve()
            study = root / 'study'
            study.write_bytes(b'{"entries":[]}')
            digest = cohort.batch.digest(study)
            for level, other in (('L3', 'L4'), ('L4', 'L3')):
                pins = {level + '-identifiers': digest, other + '-identifiers': 'a' * 64}
                with self.subTest(level=level), patch.object(cohort.batch, 'read', return_value=pins):
                    args = root, root, root, root, root, study, digest, root / 'new'
                    with self.assertRaisesRegex(Rejected, 'changed_review'):
                        cohort.run(*args, other)
                    with self.assertRaisesRegex(Rejected, 'unapproved_study'):
                        cohort.run(*args, level, prior_l2=study)
            inspect.assert_not_called()
            launch.assert_not_called()

    def test_response_binding(self):
        case = dict(url='https://fixture.invalid/page', page=dict(code=404, body='absent'))
        saved = dict(code=404, sha256=cohort.sha256(b'absent').hexdigest())
        self.assertEqual(cohort.restore(case, [saved]), [dict(url=case['url'], **case['page'])])
        for responses in ([], [saved, saved], [dict(saved, code=200)], [dict(saved, sha256='f' * 64)]):
            self.assertRaises(Rejected, cohort.restore, case, responses)
        self.assertRaises(Rejected, cohort.restore, dict(page=None), [saved])

    def test_reference_types(self):
        self.assertFalse(
            cohort.valid_reference(
                'requestFileInformation',
                dict(
                    requests=[],
                    available=True,
                    exclusive=False,
                    follow=1,
                ),
            )
        )
        for entry in ('isOffline', 'decryptIt', 'getURLTitle'):
            self.assertFalse(
                cohort.valid_reference(entry, dict(requests=[], scalar=dict(kind='bool', value='1')))
            )
        self.assertFalse(cohort.valid_reference('decryptIt', dict(requests=[], links=[None])))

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
        for state in ('different', 'not-run', 'execution-error'):
            wrong.update(status=state, reason='unavailable')
            self.assertEqual(cohort.finalize(plan, results)['verified'], 9)
        records['<script>injection</script>'] = dict(next(iter(records.values())), rank=11)
        html = dashboard.render(records, plan['entries'], results)
        self.assertIn('9 / 11', html)
        self.assertIn('Content-Security-Policy', html)
        self.assertNotIn('private-detail', html)
        self.assertNotIn('<script>injection', html)
        self.assertIn('実行エラー 1', html)
        self.assertIn('unavailable', html)
        row.update(conversion='refused', reason='unsupported_api')
        for variant in row['variants'].values():
            variant[:] = [dict(status='not-run')] * 2
        html = dashboard.render(records, plan['entries'], results)
        self.assertIn('変換不可</td><td>2</td><td>unsupported_api', html)
        self.assertIn('WASM 未実行 2', html)
        row['variants']['dsl'].pop()
        self.assertRaisesRegex(Rejected, 'missing_outcome', cohort.finalize, plan, results)
        del row['variants']['wasm']
        self.assertRaisesRegex(Rejected, 'missing_runtime', cohort.finalize, plan, results)

    def test_tool_failure(self):
        diag = b'JD2J_REJECT unsupported syntax TRY at 1:2\n'
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            for code, stdout, stderr in [
                (1, b'', diag),
                (1, b'', b'manual review'),
                (2, b'', diag * 2),
                (2, b'', b''),
                (2, b'', b'JD2J_REJECT unsupported garbage'),
                (2, b'tree', diag),
                (0, b'tree', diag),
                (0, b'', b''),
            ]:
                with self.assertRaisesRegex(ValueError, 'converter failure'):
                    features.save_translation(CompletedProcess([], code, stdout, stderr), root)
                self.assertFalse(list(root.iterdir()))
            features.save_translation(CompletedProcess([], 2, b'', diag), root)
            self.assertEqual((root / 'rejected').read_bytes(), diag.strip())

    def test_rejected_account_policy_stops_before_reference(self):
        diag = b'JD2J_REJECT unsupported syntax at 1:2'
        item = sample()[0]['entries'][0]
        item.update(sha256=cohort.sha256(b'synthetic').hexdigest(), cases=[1, 2, 3, 4])
        for method, analyze_only in (('getMaxChunks', False), ('isResumeable', False), ('getMaxChunks', True)):
            with self.subTest(method=method, analyze_only=analyze_only), TemporaryDirectory() as tmp:
                root = Path(tmp)
                (root / 'out').mkdir()
                source = root / 'inputs/trunk/src' / (item['owner'].replace('.', '/') + '.java')
                source.parent.mkdir(parents=True)
                source.write_bytes(b'synthetic')
                selected = dict(item, entry=method)
                diagnostic = diag
                if analyze_only:
                    selected.update(cases=[], position='1:2', signature='(jd.plugins.Account)int')
                    diagnostic = b'JD2J_ENTRY 1:2|(jd.plugins.Account)int\n' + diag
                purpose = 'translation-only' if analyze_only else 'isolated-methods'
                raw = json.dumps(dict(purpose=purpose, entries=[selected])).encode()
                (root / 'study.json').write_bytes(raw)
                with (
                    patch.object(features.guard, 'verify', return_value={}),
                    patch.object(features, 'Path', side_effect=lambda p, *args: root.joinpath(p.lstrip('/'), *args)),
                    patch.dict(features.os.environ, REVIEW=cohort.sha256(raw).hexdigest(), CLASSPATH='test'),
                    patch.object(features.subprocess, 'run', return_value=CompletedProcess([], 2, b'', diagnostic)),
                    patch.object(features, 'reference', return_value={}) as reference,
                ):
                    features.main()
                    reference.assert_not_called()
                folder = root / 'out/0'
                self.assertEqual((folder / 'rejected').read_bytes(), diag)
                selected['source'] = dict(sha256=item['sha256'])
                if analyze_only:
                    self.assertEqual((folder / 'entry.sha256').read_text(), features.entry_receipt(selected, folder))
                    prepared = cohort.prepare(selected, source, folder)
                    self.assertEqual(cohort.compare(selected, prepared, folder, None)['conversion'], 'refused')
                    continue
                with patch.object(cohort, 'launch') as launch:
                    results = cohort.compare_policies(
                        root, None, [(selected, source, folder)], None, root, cohort.files(root / 'out')
                    )
                    launch.assert_not_called()
                record = results[item['owner']]
                self.assertEqual(record['conversion'], 'refused')
                self.assertEqual(record['reason'], 'unsupported_syntax')
                self.assertEqual(record['reference'], 'not-run')
                self.assertEqual(record['java'], [])
                self.assertEqual(record['responses'], [])
                plan = dict(entries=[selected])
                summary = cohort.finalize(plan, results)
                self.assertEqual(summary['verified'], 0)
                self.assertEqual(summary['variants'], {rt: {'not-run': 4} for rt in ('dsl', 'wasm')})
                for change in (
                    dict(java=[{}]), dict(responses=[[]]), dict(conversion='generated'), dict(reference=None),
                    dict(reason='backend_failure'), dict(position='unknown'),
                ):
                    with patch.dict(record, **change), self.assertRaises(Rejected):
                        cohort.finalize(plan, results)
                wrong = dict(record, responses=[[], [], [], []])
                del wrong['reference']
                kind, values = ('i32', ['0', '1']) if method == 'getMaxChunks' else ('bool', ['false', 'true'])
                wrong['java'] = [dict(requests=[], scalar=dict(kind=kind, value=v)) for v in values * 2]
                with self.assertRaisesRegex(Rejected, 'invalid_refusal'):
                    cohort.finalize(plan, {item['owner']: wrong})
                for change in (dict(status='equal'), dict(result={})):
                    with patch.dict(record['variants']['dsl'][0], **change), self.assertRaises(Rejected):
                        cohort.finalize(plan, results)

    def test_policy_reference_selection(self):
        items = [dict(item, entry='getMaxChunks', cases=[1, 2, 3, 4]) for item in sample()[0]['entries'][:2]]
        raw = json.dumps(dict(purpose='isolated-methods', entries=items)).encode()
        for mask in (None, '', '1', '120', '1x', '00', '01'):
            with self.subTest(mask=mask), TemporaryDirectory() as tmp:
                root = Path(tmp)
                (root / 'study.json').write_bytes(raw)
                (root / 'out').mkdir()
                with (
                    patch.object(features.guard, 'verify', return_value={}),
                    patch.object(features, 'Path', side_effect=lambda p, *args: root.joinpath(p.lstrip('/'), *args)),
                    patch.dict(features.os.environ, REVIEW=cohort.sha256(raw).hexdigest()),
                    patch.object(features, 'build') as build,
                    patch.object(features, 'reference', side_effect=lambda *_: {}) as reference,
                ):
                    if mask is not None:
                        features.os.environ['JD2J_POLICY_MASK'] = mask
                    if mask in (None, '01'):
                        features.main()
                    else:
                        self.assertRaises(ValueError, features.main)
                self.assertEqual(build.call_count, 2 if mask is None else 0)
                self.assertEqual(reference.call_count, 4 if mask == '01' else 0)
                for call in reference.call_args_list:
                    self.assertEqual(call.args[0], items[1])

    def test_policy_report_keeps_execution_receipts(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / '0').mkdir()
            for name in ('results.json', 'guard.json', '0/method.typed', '0/module.dsl', '0/module.wasm', '0/0.json'):
                (root / name).write_bytes(b'{}')
            hashes = cohort.files(root)
            self.assertEqual(cohort.policy_report(root, hashes), {})
            for name in hashes:
                with self.subTest(name=name):
                    path = root / name
                    path.write_bytes(b'{"changed":true}')
                    self.assertRaisesRegex(Rejected, 'changed_receipt', cohort.policy_report, root, hashes)
                    if name.startswith('0/'):
                        self.assertRaisesRegex(Rejected, 'changed_receipt', cohort.checked_bytes, path, hashes)
                    path.write_bytes(b'{}')

    def test_policy_generation_before_reference(self):
        plan, records, _ = sample()
        plan['entries'] = plan['entries'][:5]
        cases = [dict(url='https://fixture.invalid/chunks', args=[mode], page=None) for mode in feature.ACCOUNT_MODES]
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            stage = root / 'stage'
            stage.mkdir()
            destination = root / 'comparison'
            destination.mkdir()
            (destination / 'guard.json').write_bytes(b'{}')
            source = root / 'Sample.java'
            source.write_bytes(b'synthetic')
            digest = cohort.sha256(source.read_bytes()).hexdigest()
            entries = []
            for i, item in enumerate(plan['entries']):
                item.update(entry='getMaxChunks', cases=cases, source=dict(sha256=digest))
                folder = destination / str(i)
                folder.mkdir()
                (folder / 'method.typed').write_bytes(b'tree')
                entries.append((item, source, folder))

            def references(cache, job, out, *, study, policy_mask):
                self.assertEqual((job, study, policy_mask), ('features', ('plan', 'digest'), '10001'))
                self.assertEqual(out, root / 'comparison-references')
                self.assertEqual(wasm.call_count, 3)
                out.mkdir()
                (out / 'guard.json').write_bytes(b'{}')
                for i in (0, 4):
                    folder = out / str(i)
                    folder.mkdir()
                    for j, case in enumerate(cases):
                        row = dict(requests=[], responses=[], scalar=dict(kind='i32', value=str(j)))
                        row['receipt'] = features.receipt(entries[i][0], case, row)
                        (folder / f'{j}.json').write_text(json.dumps(row))

                return cohort.files(out)

            program = dict(manifest=dict(methods=['check_availability']))
            ready = program, {}
            data = b'ir', b'dsl', 0
            args = root, ('plan', 'digest'), entries, ('compiler', 'executor'), stage, cohort.files(destination)
            with (
                patch.object(cohort, 'launch') as never,
                patch.object(feature, 'translate', side_effect=Rejected('invalid_tree')),
            ):
                self.assertRaisesRegex(Rejected, 'invalid_tree', cohort.compare_policies, *args)
                never.assert_not_called()
            with (
                patch.object(cohort, 'launch', side_effect=references) as launch,
                patch.object(cohort.coverage, 'private_input'),
                patch.object(feature, 'translate', side_effect=[ready, Rejected('limit'), ready, ready, ready]),
                patch.object(cohort.driver, 'generate', side_effect=[data, Rejected('unsupported_api'), data, data]),
                patch.object(cohort.driver, 'wasm', side_effect=[b'wasm', Rejected('unsupported'), b'wasm']) as wasm,
                patch.object(cohort, 'observe', side_effect=lambda *a: dict(status='equal', result=a[-1])) as observe,
            ):
                outcomes = cohort.compare_policies(*args)
                launch.assert_called_once()
                self.assertEqual(observe.call_count, 16)
            summary = cohort.finalize(plan, outcomes)
            self.assertEqual(summary['verified'], 2)
            self.assertEqual(summary['variants'], {rt: {'equal': 8, 'not-run': 12} for rt in ('dsl', 'wasm')})
            page = dashboard.render(records, plan['entries'], outcomes)
            self.assertIn('Java 未実行 4', page)
            for i in (1, 2, 3):
                self.assertEqual([p.name for p in (destination / str(i)).iterdir()], ['method.typed'])
            with (
                patch.object(cohort, 'launch') as launch,
                patch.object(feature, 'translate', return_value=ready),
                patch.object(cohort.driver, 'generate', return_value=data),
                patch.object(cohort.driver, 'wasm', side_effect=Rejected('backend_failure')),
            ):
                with self.assertRaisesRegex(Rejected, 'backend_failure'):
                    cohort.compare_policies(root, None, entries[1:2], args[3], stage, args[5])
                launch.assert_not_called()
            self.assertRaisesRegex(Rejected, 'unexpected_reference', cohort.compare_policies, *args)

    def test_swapped_references(self):
        item = sample()[0]['entries'][0]
        item['source'] = dict(sha256=cohort.sha256(b'original').hexdigest())
        with TemporaryDirectory() as tmp:
            folder = Path(tmp)
            source = folder / 'Sample.java'
            source.write_bytes(b'original')
            (folder / 'method.typed').write_bytes(b'tree')
            for i, case in enumerate(item['cases']):
                row = dict(requests=[], responses=[], scalar=dict(kind='text', value=str(i)))
                row['receipt'] = features.receipt(item, case, row)
                (folder / f'{1 - i}.json').write_text(json.dumps(row))
            with self.assertRaisesRegex(Rejected, 'changed_reference'):
                cohort.prepare(item, source, folder)

    def test_reference_integrity(self):
        item = sample()[0]['entries'][7]
        item['source'] = dict(sha256=cohort.sha256(b'original').hexdigest())
        for edit in ('clean', 'request', 'response', 'hash', 'source', 'conflict', 'unknown'):
            with self.subTest(edit=edit), TemporaryDirectory() as tmp:
                root = Path(tmp)
                source = root / 'Sample.java'
                source.write_bytes(b'changed' if edit == 'source' else b'original')
                (root / 'rejected').write_bytes(
                    b'unknown' if edit == 'unknown' else b'JD2J_REJECT unsupported API at 1:2'
                )
                if edit == 'conflict':
                    (root / 'method.typed').write_bytes(b'tree')
                for i, case in enumerate(item['cases']):
                    page = case['page']
                    receipt = dict(code=page['code'], sha256=cohort.sha256(page['body'].encode()).hexdigest())
                    raw = dict(
                        requests=[['GET', '/page', False]],
                        responses=[receipt],
                        scalar=dict(kind='bool', value='false'),
                    )
                    if i == 1:
                        if edit == 'request':
                            raw['requests'][0][2] = 0
                        if edit == 'response':
                            receipt['code'] = 200
                        if edit == 'hash':
                            receipt['sha256'] = 'f' * 64
                    raw['receipt'] = features.receipt(item, case, raw)
                    (root / f'{i}.json').write_text(json.dumps(raw))
                if edit == 'clean':
                    result = cohort.compare(item, cohort.prepare(item, source, root), root, None)
                    self.assertEqual(result['conversion'], 'refused')
                    self.assertEqual(len(result['java']), 2)
                    self.assertEqual(result['position'], '1:2')
                    self.assertTrue(all(t['status'] == 'not-run' for t in result['variants']['dsl']))
                    cohort.check_references(item, root, result)
                    for key, value in [('responses', [[]]), ('java', result['java'][:1])]:
                        with self.assertRaisesRegex(Rejected, 'changed_receipt'):
                            cohort.check_references(item, root, dict(result, **{key: value}))
                    result['responses'][0][0]['code'] = 410
                    with self.assertRaisesRegex(Rejected, 'changed_receipt'):
                        cohort.check_references(item, root, result)
                else:
                    with self.assertRaises(Rejected):
                        cohort.prepare(item, source, root)
                    if edit in ('request', 'response', 'hash'):
                        self.assertEqual(cohort.batch.read(root / 'invalid-reference.json')['case'], 1)
                self.assertFalse(list(root.glob('module.*')))

    def test_reference_waits_for_handler(self):
        stopping = Event()

        class Server(features.replay.FixtureServer):
            def shutdown(self):
                stopping.set()
                super().shutdown()

        class Handler(features.replay.Replay):
            def do_GET(self):
                self.server.events.append(['GET', '/page', False])
                self.send_response_only(200)
                self.send_header('Content-Length', '0')
                self.end_headers()
                if stopping.wait(3):
                    self.server.responses.append(dict(code=200))

        def invoke(_, port, feature):
            with socket.create_connection(('127.0.0.1', port), timeout=3) as sock:
                sock.sendall(f'GET /page HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\n\r\n'.encode())
                self.assertIn(b'200', sock.recv(1024))
            return {}

        item = sample()[0]['entries'][7]
        with (
            patch.object(features.replay, 'FixtureServer', Server),
            patch.object(features.replay, 'Replay', Handler),
            patch.object(features.replay, 'sidecar', invoke),
        ):
            observed = features.reference(item, item['cases'][0])
        self.assertEqual(observed['responses'], [dict(code=200)])

    def test_bridge_evidence(self):
        replay = features.replay
        for raw in (
            b'{"scalar":{"kind":"null","kind":"defect"}}',
            b'{"scalar":null,"scalar":true}',
            b'{"status":NaN}',
        ):
            self.assertRaises(ValueError, replay.read_record, raw)
        with HTTPServer(('127.0.0.1', 0), replay.Replay) as server:
            server.case = dict(job='feature', steps=[dict(path='/page', body='test', code=200)])
            for request in [
                'bad request with excess tokens\r\n',
                'GET //page HTTP/1.1\r\nHost: {host}\r\n',
                'GET /page HTTP/1.1\r\nHost: {host}\r\nProxy-Authorization: synthetic\r\n',
                'GET /page HTTP/1.1\r\nHost: {host}\r\nAuthorization: synthetic\r\n',
                'GET /page HTTP/1.1\r\nHost: {host}\r\nCookie: synthetic\r\n',
                'GET /page HTTP/1.1\r\nHost: {host}\r\nHost: {host}\r\n',
            ]:
                server.events, server.responses = [], []
                server.timeout = 3
                thread = Thread(target=server.handle_request, daemon=True)
                thread.start()
                with socket.create_connection(server.server_address, timeout=3) as conn:
                    conn.sendall((request.format(host=f'127.0.0.1:{server.server_port}') + '\r\n').encode())
                    while conn.recv(4096):
                        pass
                thread.join(timeout=4)
                self.assertFalse(thread.is_alive())
                self.assertEqual(server.events, ['unexpected request'])
                self.assertEqual(server.responses, [])

    def test_interrupted_output(self):
        body = b'{"result":{"plan":{}}}'
        with patch(
            'compiler.driver.subprocess.run',
            side_effect=[
                CompletedProcess([], 1, body, b'failed'),
                TimeoutExpired('compat', 1, output=body),
            ],
        ):
            for _ in range(2):
                self.assertRaisesRegex(
                    Rejected, 'runtime_unsafe_result', cohort.observe, 'compat', {}, 'getURLTitle', {}, {}
                )

    def test_observer_failures(self):
        with patch(
            'compiler.driver.invoke',
            side_effect=[
                FileNotFoundError(),
                TimeoutExpired('test', 1),
                b'{',
                b'{"d":1,"d":2}',
                b'{"result":{"plan":{}}}',
            ],
        ):
            for status, reason in (
                ('not-run', 'not-started'),
                ('execution-error', 'runtime_timeout'),
                ('execution-error', 'runtime_invalid_output'),
                ('execution-error', 'runtime_invalid_output'),
            ):
                row = cohort.observe(None, {}, 'getURLTitle', {}, {})
                self.assertEqual(row, dict(status=status, reason=reason, result=None))
            self.assertRaisesRegex(
                Rejected, 'runtime_unsafe_result', cohort.observe, None, {}, 'getURLTitle', {}, {}
            )

    def test_runtime_outcomes(self):
        reply = dict(
            requests=[],
            result=dict(api='1.0', status='ok'),
            scalar=dict(kind='text', value='x'),
            follow=False,
            available=False,
            cookie=False,
            exclusive=False,
        )
        for update, state, reason in [
            (dict(scalar=dict(kind='garbage', value='')), 'execution-error', 'runtime_invalid_output'),
            (dict(scalar=dict(kind='null', value='bad')), 'execution-error', 'runtime_invalid_output'),
            (dict(result=dict(api='1.0', status='unavailable')), 'different', 'different_output'),
            (dict(result=dict(api='1.0', status='ok', metadata={})), 'different', 'different_output'),
            (dict(exclusive=True), 'different', 'different_output'),
        ]:
            with patch('compiler.driver.invoke', return_value=json.dumps(dict(reply, **update)).encode()):
                result = cohort.observe(None, {}, 'getURLTitle', {}, {})
                self.assertEqual((result['status'], result['reason']), (state, reason))

    def test_replay_difference(self):
        item = dict(sample()[0]['entries'][0], source={})
        program = dict(manifest=dict(methods=['check_availability']))
        prepared = b'original', b'tree', [{'requests': []}] * 2, [[], []], [[], []]
        with (
            TemporaryDirectory() as tmp,
            patch('compiler.feature.translate', return_value=(program, {})) as translate,
            patch('compiler.driver.generate', return_value=(b'ir', b'dsl', 0)),
            patch('compiler.driver.wasm', return_value=b'wasm'),
            patch(
                'compiler.driver.invoke',
                side_effect=[
                    Rejected(k)
                    for k in ('different_requests', 'different_cookie', 'runtime_limit', 'different_requests')
                ],
            ),
        ):
            result = cohort.compare(item, prepared, Path(tmp), ('compiler', 'executor'))
            self.assertEqual(result['conversion'], 'generated')
            self.assertEqual(len(result['hashes']), 4)
            self.assertEqual([v['status'] for v in result['variants']['dsl']], ['different', 'different'])
            self.assertEqual(result['variants']['dsl'][1]['reason'], 'different_cookie')
            self.assertEqual(result['variants']['wasm'][0]['status'], 'execution-error')
            translate.side_effect = Rejected('source_mismatch')
            self.assertRaisesRegex(
                Rejected, 'source_mismatch', cohort.compare, item, prepared, Path(tmp), None
            )
