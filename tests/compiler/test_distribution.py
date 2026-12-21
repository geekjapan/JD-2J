from base64 import b64decode, b64encode
from copy import deepcopy
from dataclasses import replace
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
import unittest

from compiler.crawler import Crawlers
from compiler.distribution import package, release_id, request
from compiler.lower import Rejected
from compiler.review import Approval, fingerprint
from test_track import MAPPER, ORIGIN, approved, fixture, snapshot


def authorization(result, runtime, head):
    record = result['record']
    proof = fingerprint(result['plugin'], runtime, head, record, result['payloads'][runtime])
    return Approval(
        proof,
        1,
        'fixture-author',
        'fixture-reviewer',
        frozenset(['macos', 'linux', 'windows']),
        frozenset(['plain', 'encoded']),
        'ALLOW',
        True,
    )


class Distribution(unittest.TestCase):
    candidate = None

    @classmethod
    def setUpClass(cls):
        temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(temp.cleanup)
        root = cls.root = Path(temp.name)
        cls.head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
        cls.builder = Crawlers(root, {})
        cls.results = []
        cls.now = int(time.time())
        for revision in (1, 2):
            snap = snapshot(root, revision, fixture(root / str(revision), revision))
            cls.builder.approvals = {MAPPER: approved(root, snap.pin['sha256'], revision)}
            cls.results.append(cls.builder(MAPPER, 'src/' + MAPPER.replace('.', '/') + '.java', snap))
        cls.client = cls.candidate or root / ('pluginctl.exe' if os.name == 'nt' else 'pluginctl')
        key = root / ('testkey.exe' if os.name == 'nt' else 'testkey')
        builds = [['-tags', 'signing_fixture', '-o', key, './tests/signing']]
        if cls.candidate is None:
            builds.append(['-o', cls.client, './cmd/pluginctl'])
        for args in builds:
            subprocess.run(
                ['go', 'build', '-mod=readonly', '-trimpath', '-buildvcs=false', *args], check=True
            )
        def start():
            signer = subprocess.Popen([key], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
            cls.addClassCleanup(cls.stop, signer)
            public = signer.stdout.readline().decode().strip()
            if len(bytes.fromhex(public)) != 32:
                raise AssertionError('missing test key')
            return public, signer

        cls.public, cls.signer = start()
        cls.next_key, cls.next_signer = start()

    @staticmethod
    def stop(signer):
        signer.stdin.close()
        signer.stdout.close()
        if signer.wait(timeout=10):
            raise AssertionError('signing fixture')

    def sign(self, body, signer=None):
        signer = signer or self.signer
        signer.stdin.write(b64encode(body) + b'\n')
        signer.stdin.flush()
        return b64decode(signer.stdout.readline().strip(), validate=True)

    def build(self, runtime, version, sequence, rotate=False, **kw):
        target = self.results[version - 1]
        options = dict(sequence=sequence, issued=self.now - 10, expires=self.now + 3600, rollout=100)
        options.update(kw)
        args = (target, runtime, self.head, authorization(target, runtime, self.head), self.builder)
        public, signer = (self.next_key, self.next_signer) if rotate else (self.public, self.signer)
        permit = release_id(public, request(*args, **options))
        def sign(key, data):
            self.assertEqual(key, public)
            return self.sign(data, signer)

        return package(*args, sign, public=public, permit=permit, **options)

    def test_release_authority(self):
        target = self.results[0]
        authority = authorization(target, 'dsl', self.head)
        other = deepcopy(target)
        other['record']['license_text'] += ' edited'

        for result, approval in [
            (dict(status='held'), authority),
            (target, None),
            (target, replace(authority, rights='HOLD')),
            (target, replace(authority, merged=False)),
            (target, replace(authority, tested=frozenset(['linux']))),
            (target, replace(authority, reviewer=authority.author)),
            (other, authority),
            (self.results[1], authority),
        ]:
            reason = 'untested_update' if result['status'] == 'held' else 'unsigned_update'
            with self.assertRaisesRegex(Rejected, reason):
                request(result, 'dsl', self.head, approval, self.builder,
                        sequence=1, issued=10, expires=100, rollout=10)

    def test_release_decision(self):
        target = self.results[0]
        args = (target, 'dsl', self.head, authorization(target, 'dsl', self.head), self.builder)
        terms = dict(sequence=2, issued=10, expires=100, rollout=10)
        permit = release_id(self.public, request(*args, **terms))
        for field, value in [('public', '0' * 64), ('sequence', 3), ('issued', 11), ('expires', 101),
                             ('rollout', 50), ('rollback_of', 2), ('permit', None)]:
            with self.subTest(field=field), self.assertRaisesRegex(Rejected, 'unapproved_release'):
                package(*args, lambda *_: self.fail('stale approval sent to signer'),
                        **(dict(terms, public=self.public, permit=permit) | {field: value}))

        for sign in (lambda _, raw: self.sign(raw, self.next_signer), lambda _, raw: self.sign(raw + b' ')):
            with self.assertRaisesRegex(Rejected, 'denied'):
                package(*args, sign, public=self.public, permit=permit, **terms)

    def test_crawler_registry(self):
        binary = sha256(self.client.read_bytes()).hexdigest()
        for runtime in ['dsl', 'wasm']:
            with self.subTest(runtime=runtime):
                self.exercise(runtime)
        self.assertEqual(sha256(self.client.read_bytes()).hexdigest(), binary)

    def exercise(self, runtime):
        folder = self.root / ('queue-' + runtime)
        folder.mkdir(mode=0o700)

        stable = self.root / ('stable-' + runtime)
        stable.mkdir(mode=0o700)

        def client(action, *args, data=b'', fail=False, cohort=0, dest=folder, key=self.public, reason=None):
            cmd = [
                self.client,
                action,
                '-dir',
                dest,
                '-key',
                key,
                '-id',
                'fixture-mapper',
                '-runtime',
                runtime,
                '-origin',
                ORIGIN,
                '-cohort',
                str(cohort),
                *args,
            ]
            result = subprocess.run(
                cmd, input=data, capture_output=True, env=dict(os.environ, PATH='', JAVA_HOME=''), timeout=12
            )
            self.assertEqual(result.returncode, 1 if fail else 0, result.stderr[:120])
            if fail:
                self.assertEqual(result.stdout, b'')
                self.assertNotIn(ORIGIN.encode(), result.stderr)
                if reason:
                    self.assertEqual(result.stderr.strip(), reason)
            return result.stdout

        def active(version):
            self.assertEqual(
                json.loads(client('crawl', ORIGIN + '/old/check')), [ORIGIN + f'/v{version}/check']
            )

        one = self.build(runtime, 1, 1)
        two = self.build(runtime, 2, 2, rollout=10)
        self.assertEqual(two, self.build(runtime, 2, 2, rollout=10))
        prefix, body = two[64:].split(b'\n', 1)
        self.assertEqual(prefix, b'JD-2J crawler package v1')
        doc = json.loads(body)
        digest = sha256(b64decode(doc['draft']['payload'])).hexdigest()
        self.assertEqual(doc['sbom']['components'][0]['hashes'][0]['content'], digest)
        self.assertEqual(doc['provenance']['subject'][0]['digest']['sha256'], digest)
        self.assertIn(doc['manifest']['source']['copyright'], doc['notice'])
        self.assertEqual(doc['draft']['license'], self.results[1]['record']['license_text'])
        client('install', data=one, fail=True)
        client('install', '-sha256', sha256(two).hexdigest(), data=one, fail=True)
        client('install', '-sha256', sha256(one).hexdigest(), data=one)
        client('install', '-sha256', sha256(one).hexdigest(), data=one, cohort=99, dest=stable)
        client('install', data=two, cohort=99, dest=stable, fail=True)
        active(1)
        blocked = self.root / ('blocked-' + runtime)
        blocked.mkdir(mode=0o700)
        client('install', '-sha256', sha256(one).hexdigest(), data=one, dest=blocked)
        client('reject', '-revision', '2', dest=blocked)
        client('install', data=two, dest=blocked, fail=True, reason=b'denied')
        self.assertEqual(json.loads(client('crawl', ORIGIN + '/old/check', dest=blocked)), [ORIGIN + '/v1/check'])
        client('crawl', 'https://outside.example/old/a', fail=True)
        client('install', data=two, cohort=10, fail=True)
        for bad in [
            b'',
            two[64:],
            two[:-1],
            two[:100],
            bytes([two[0] ^ 1]) + two[1:],
            self.build(runtime, 2, 2, expires=self.now - 1),
            self.build(runtime, 2, 2, issued=self.now + 1800),
            b'x' * (2 << 20),
        ]:
            client('install', data=bad, fail=True)
        for part in ['sbom', 'provenance', 'notice', 'manifest']:
            invalid = deepcopy(doc)
            del invalid[part]
            changed = prefix + b'\n' + json.dumps(invalid, separators=(',', ':')).encode()
            client('install', data=self.sign(changed) + changed, fail=True)
        changed = two[64:].replace(
            b'"expected":"https://files.example/v2/', b'"expected":"https://files.example/v3/'
        )
        self.assertNotEqual(changed, two[64:])
        client('install', data=self.sign(changed) + changed, fail=True)
        active(1)
        client('install', data=two, cohort=9)
        active(2)
        staged = self.root / ('stage-' + runtime)
        client('stage', staged)
        self.assertEqual(list(staged.iterdir()), [staged / f'fixture-mapper.{runtime}.jd2j'])
        self.assertEqual(next(staged.iterdir()).read_bytes(), two)
        client('stage', staged, fail=True)
        for stale in [one, two, self.build(runtime, 1, 3), self.build(runtime, 1, 3, rollback_of=3)]:
            client('install', data=stale, fail=True)
        active(2)
        with self.assertRaises(Rejected):
            self.build(runtime, 2, 3, rollback_of=2)
        recovery = self.build(runtime, 1, 3, rollback_of=2, expires=self.now + 7200)
        start = time.monotonic_ns()
        client('install', data=recovery)
        active(1)
        elapsed = (time.monotonic_ns() - start) // 1000
        client('install', data=recovery, cohort=99, dest=stable)
        self.assertEqual(
            json.loads(client('crawl', ORIGIN + '/old/check', dest=stable)), [ORIGIN + '/v1/check']
        )
        rejected = self.build(runtime, 2, 4)
        for dest in (folder, stable):
            client('install', data=two, fail=True, dest=dest)
            client('install', data=rejected, fail=True, dest=dest)
        active(1)
        client('reject', '-revision', '1', fail=True)
        client('reject', '-revision', '3')
        renewal = self.build(runtime, 1, 5, rotate=True)
        pin = sha256(renewal).hexdigest()
        client('install', '-previous-key', self.public, data=renewal, key=self.next_key, fail=True)
        client('install', '-sha256', pin, data=renewal, key=self.next_key, fail=True)
        client('install', '-previous-key', self.public, '-sha256', pin, key=self.next_key, data=renewal)
        client('crawl', ORIGIN + '/old/check', fail=True)
        previous = self.build(runtime, 1, 6)
        client('install', '-previous-key', self.next_key, '-sha256', sha256(previous).hexdigest(),
               data=previous, fail=True)
        self.assertEqual(json.loads(client('crawl', ORIGIN + '/old/check', key=self.next_key)),
                         [ORIGIN + '/v1/check'])
        operation = 'packaged-update' if self.candidate else 'update-dry-run'
        print(f'{operation} {runtime} rollback_us={elapsed} rebuilds=0', flush=True)
