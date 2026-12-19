from base64 import b64decode
from copy import deepcopy
from dataclasses import replace
from hashlib import sha256
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from compiler import repair
from compiler.batch import assessment
from compiler.driver import ROOT, build, invoke, wasm
from compiler.lower import Rejected
from compiler.review import Approval, fingerprint, intervention, propose, select

HEAD = 'a' * 40
PLUGIN = 'direct-example'
DIRECT = (ROOT / 'plugins/examples/direct.yaml').read_bytes()
SOURCE = sha256((ROOT / 'plugins/examples/recipe.md').read_bytes()).hexdigest()
CASES = ['one', 'two']
CHECKS = frozenset({'linux', 'windows', 'macos'})


def verified(payload, manifest, runtime='dsl'):
    version = manifest['version']
    artifact = dict(
        version=version, api='1.0', manifest=manifest, hashes={runtime: sha256(payload).hexdigest()}
    )
    states = {name: dict(status='equal', differences=[]) for name in CASES}
    return dict(
        source=dict(revision=1, sha256=SOURCE),
        scope=dict(cases=CASES, feature='prepare_download'),
        full_class='verified',
        gaps=[],
        redistribution='ALLOW',
        variants={runtime: assessment(artifact, None, states)},
    )


def receipt(row, payload, runtime='dsl'):
    proof = fingerprint(PLUGIN, runtime, HEAD, row, payload)
    return Approval(proof, 1, 'author', 'review', CHECKS, frozenset(CASES), 'ALLOW', True)


class Review(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        folder = TemporaryDirectory()
        cls.addClassCleanup(folder.cleanup)
        cls.compiler, cls.inspector = build(Path(folder.name).resolve())

    def test_only_draft(self):
        requests = []

        def capture(**kw):
            requests.append(kw)
            return 1

        branch = 'repair/' + HEAD[:12]
        permit = {branch: HEAD}
        failed = assessment(
            {'version': '1.0.0'}, None, {'private-text': {'status': 'different', 'differences': ['metadata']}}
        )
        self.assertEqual(propose(failed, HEAD, permit, capture), 1)
        self.assertEqual(len(requests), 1)
        req = requests[0]
        self.assertEqual(set(req), {'repository_full_name', 'base', 'head', 'draft', 'title', 'body'})
        self.assertEqual(req['repository_full_name'], 'geekjapan/JD-2J')
        self.assertEqual((req['base'], req['head']), ('main', branch))
        self.assertIs(req['draft'], True)
        self.assertIn(HEAD, req['body'])
        self.assertNotIn('private-text', str(req))
        for reason, head, grants in [
            ('equal', HEAD, permit),
            ('not-run', HEAD, permit),
            ('private-text', HEAD, permit),
            ('different', 'main', permit),
            ('unsupported', HEAD, {}),
            ('refused', HEAD, {branch: 'c' * 40}),
        ]:
            with self.assertRaises(Rejected):
                propose(dict(status=reason), head, grants, capture)
        self.assertEqual(len(requests), 1)

    def test_failed_batch_to_draft(self):
        branch = 'repair/' + HEAD[:12]
        failed = assessment(None, 'private-reason', {'private-case': dict(status='unsupported')})
        data = dict(schema='1.0', records={'private-owner': dict(variants=dict(wasm=failed))})
        commit = dict(object=dict(type='commit', sha=HEAD))
        pr = dict(
            number=2,
            draft=True,
            head=dict(repo=dict(full_name=repair.REPO), sha=HEAD, ref=branch),
            base=dict(ref='main'),
        )
        with TemporaryDirectory() as tmp, patch.object(repair, 'github') as send:
            index = Path(tmp) / 'index.json'
            index.write_text(json.dumps(data))
            args = (index, 'private-owner', 'wasm', HEAD)
            request = repair.draft(*args)
            self.assertIs(request['draft'], True)
            self.assertNotIn('private', str(request))
            send.assert_not_called()
            rules = [
                dict(type=kind, ruleset_source_type='Repository', ruleset_source=repair.REPO, ruleset_id=42)
                for kind in ('update', 'deletion')
            ]
            guard = dict(id=42, rules=rules, target='branch', enforcement='active', bypass_actors=[])
            for invalid in (
                [rules[:1]],
                [rules[1:]],
                [rules, dict(guard, bypass_actors=[{}])],
                [rules, dict(guard, enforcement='disabled')],
                [rules, dict(guard, bypass_actors=None)],
            ):
                send.side_effect = invalid
                with self.assertRaisesRegex(Rejected, 'mutable_branch'):
                    repair.draft(*args, submit=True)
                self.assertTrue(all(len(call.args) == 1 for call in send.call_args_list))
                send.reset_mock()
            send.side_effect = [rules, guard, dict(object=dict(type='commit', sha='b' * 40))]
            with self.assertRaisesRegex(Rejected, 'unapproved_branch'):
                repair.draft(*args, submit=True)
            send.assert_called_with('git/ref/heads/' + branch)
            send.reset_mock()
            send.side_effect = [rules, guard, commit, pr]
            self.assertEqual(repair.draft(*args, submit=True), dict(number=2, draft=True))
            self.assertEqual(send.call_count, 4)
            self.assertEqual(send.call_args_list[0].args[0], 'rules/branches/repair%2F' + HEAD[:12])
            send.assert_called_with('pulls', request)
            self.assertNotIn('private', str(send.call_args_list))
            send.side_effect = [rules, guard, commit, dict(pr, draft=False)]
            with self.assertRaisesRegex(Rejected, 'inspect_draft'):
                repair.draft(*args, submit=True)

    def test_keep_validated_version(self):
        first = json.loads(invoke(self.inspector, DIRECT, '-check-dsl'))
        good = verified(DIRECT, first)
        old = select(None, PLUGIN, 'dsl', HEAD, good, DIRECT, receipt(good, DIRECT), inspector=self.inspector)
        self.assertEqual(old.version, (1, 0, 0))
        payload = DIRECT.replace(b'1.0.0', b'1.0.1')
        new = verified(payload, dict(first, version='1.0.1'))
        proof = receipt(new, payload)
        attempts = 0

        def check(row=new, review=proof, data=payload, head=HEAD):
            nonlocal attempts
            attempts += 1
            self.assertIs(select(old, PLUGIN, 'dsl', head, row, data, review, inspector=self.inspector), old)

        for changes in (
            dict(merged=False),
            dict(author='Review'),
            dict(reviewer=''),
            dict(pull=0),
            dict(tested=CHECKS - {'windows'}),
            dict(rights='HOLD'),
            dict(required=frozenset({'one'})),
            dict(proof=old.proof),
        ):
            check(review=replace(proof, **changes))
        check(review=None)
        check(head='c' * 40)
        check(data=b'replaced')
        check(review=receipt(new, b'replaced'), data=b'replaced')
        self.assertIsNone(select(None, PLUGIN, 'dsl', HEAD, new, payload, None, inspector=self.inspector))
        for mutate in (
            lambda r, v: r.update(redistribution='HOLD'),
            lambda r, v: r.update(gaps=['other-functions-not-tested']),
            lambda r, v: r.update(full_class='unmeasured'),
            lambda r, v: r['source'].update(sha256=''),
            lambda r, v: v.update(translation='refused'),
            lambda r, v: v.update(refusal='unsupported_api'),
            lambda r, v: v.update(intervention='review'),
            lambda r, v: v['cases'].pop('two'),
            lambda r, v: v['cases']['one'].update(differences=['cookie']),
            lambda r, v: v['cases']['two'].update(status='not-run'),
            lambda r, v: v['cases']['one'].update(status='unsupported'),
            lambda r, v: v['cases']['one'].update(status='different'),
            lambda r, v: v['artifact'].update(version='1.0.0'),
            lambda r, v: v['artifact'].update(version='0.2.0'),
            lambda r, v: v['artifact'].update(api='2.0'),
            lambda r, v: v.update(artifact=None),
        ):
            copy = deepcopy(new)
            mutate(copy, copy['variants']['dsl'])
            check(copy, receipt(copy, payload))
        for invalid in (
            b'broken',
            payload.replace(b'direct-example', b'wrong-plugin'),
            payload.replace(b'1.0.1', b'1.0.2'),
            payload.replace(b'local', b'external'),
        ):
            row = verified(invalid, dict(first, version='1.0.1'))
            check(row, receipt(row, invalid), invalid)
        for mutate in (
            lambda r: r['source'].update(revision=2),
            lambda r: r['source'].update(sha256='f' * 64),
            lambda r: r['scope'].update(feature='crawl_links'),
            lambda r: r['variants']['dsl']['artifact'].update(version='1.2.3'),
        ):
            row = deepcopy(new)
            mutate(row)
            check(row, receipt(row, payload))
        self.assertEqual(attempts, 36)
        chosen = select(old, PLUGIN, 'dsl', HEAD, new, payload, proof, inspector=self.inspector)
        self.assertEqual(chosen.version, (1, 0, 1))
        self.assertEqual(chosen.digest, sha256(payload).hexdigest())
        self.assertEqual(old.digest, sha256(DIRECT).hexdigest())
        raw = b64decode(json.loads(invoke(self.compiler, DIRECT))['ir'])
        module = wasm(self.compiler, raw)
        manifest = dict(first, runtime='wasm')
        item = verified(module, manifest, 'wasm')
        approval = receipt(item, module, 'wasm')
        selected = select(None, PLUGIN, 'wasm', HEAD, item, module, approval, inspector=self.inspector)
        self.assertEqual(selected.digest, sha256(module).hexdigest())
        for invalid in (b'invalid', module[:-1], DIRECT):
            row = verified(invalid, manifest, 'wasm')
            self.assertIsNone(
                select(
                    None,
                    PLUGIN,
                    'wasm',
                    HEAD,
                    row,
                    invalid,
                    receipt(row, invalid, 'wasm'),
                    inspector=self.inspector,
                )
            )
            attempts += 1
        print(f'promotion: refused={attempts} unexpected=0 approved=2')

    def test_update_counts(self):
        self.assertEqual(
            intervention({1: 'manual', 2: 'automatic', 3: 'unknown'}),
            dict(updates=3, manual=1, unknown=1, rate=None),
        )
        self.assertIsNone(intervention({})['rate'])
        self.assertEqual(intervention({1: 'automatic', 2: 'manual'})['rate'], 0.5)
        with self.assertRaises(Rejected):
            intervention({1: 'invalid'})
