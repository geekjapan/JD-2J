from copy import deepcopy
from dataclasses import replace
from hashlib import sha256
import unittest

from compiler.batch import assessment
from compiler.lower import Rejected
from compiler.review import Approval, fingerprint, intervention, propose, select

HEAD = 'a' * 40
SOURCE = 'b' * 64
CASES = ['one', 'two']
CHECKS = frozenset({'linux', 'windows', 'macos'})


def verified(payload, version='1.0.0', runtime='dsl'):
    artifact = dict(version=version, api='1.0', hashes={runtime: sha256(payload).hexdigest()})
    states = {name: dict(status='equal', differences=[]) for name in CASES}
    return dict(
        source=dict(revision=1, sha256=SOURCE),
        scope=dict(cases=CASES),
        full_class='verified',
        gaps=[],
        redistribution='ALLOW',
        variants={runtime: assessment(artifact, None, states)},
    )


def receipt(row, payload, runtime='dsl'):
    proof = fingerprint('local', runtime, HEAD, row, payload)
    return Approval(proof, 1, 'author', 'review', CHECKS, frozenset(CASES), 'ALLOW', True)


class Review(unittest.TestCase):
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

    def test_keep_validated_version(self):
        good = verified(b'old')
        old = select(None, 'local', 'dsl', HEAD, good, b'old', receipt(good, b'old'))
        self.assertEqual(old.version, (1, 0, 0))
        payload = b'new'
        new = verified(payload, '1.0.1')
        proof = receipt(new, payload)
        attempts = 0

        def check(row=new, review=proof, data=payload, head=HEAD):
            nonlocal attempts
            attempts += 1
            self.assertIs(select(old, 'local', 'dsl', head, row, data, review), old)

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
        self.assertIsNone(select(None, 'local', 'dsl', HEAD, new, payload, None))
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
        self.assertEqual(attempts, 28)
        chosen = select(old, 'local', 'dsl', HEAD, new, payload, proof)
        self.assertEqual(chosen.version, (1, 0, 1))
        self.assertEqual(chosen.digest, sha256(payload).hexdigest())
        self.assertEqual(old.digest, sha256(b'old').hexdigest())
        print(f'promotion: refused={attempts} unexpected=0 approved=1')

    def test_update_counts(self):
        self.assertEqual(
            intervention({1: 'manual', 2: 'automatic', 3: 'unknown'}),
            dict(updates=3, manual=1, unknown=1, rate=None),
        )
        self.assertIsNone(intervention({})['rate'])
        self.assertEqual(intervention({1: 'automatic', 2: 'manual'})['rate'], 0.5)
        with self.assertRaises(Rejected):
            intervention({1: 'invalid'})
