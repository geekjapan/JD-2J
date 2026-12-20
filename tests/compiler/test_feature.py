from base64 import b64encode
from collections import Counter
from hashlib import sha256
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

from compiler import cohort, feature, survey
from compiler.driver import ROOT, build, diagnose, generate, invoke, wasm
from compiler.lower import Rejected


class Survey(unittest.TestCase):
    def test_calls_and_parent(self):
        items = {
            'first': dict(api_surface=['Thing#use()void'], scoped_references=[], level='L1'),
            'second': dict(
                api_surface=['Thing#use()void'], scoped_references=['Thing#use()void'], level='L2'
            ),
        }
        edge = dict(kind='call', source='first', target='Thing', method='use()void')
        calls = survey.analyze(
            items,
            [
                dict(kind='extends', source='first', target='base'),
                dict(edge, source='base', target='Inherited'),
                edge,
                edge,
                dict(edge, source='second', position='file:5:7'),
                dict(edge, source='second', position='file:8:7'),
                dict(kind='unresolved-call', source='second'),
            ],
            {'second': Counter({'5:7': 1})},
        )
        self.assertEqual(
            calls,
            [
                dict(
                    signature='Thing#use()void',
                    family='other',
                    baseline_sites=1,
                    baseline_classes=1,
                    outside_sites=3,
                    outside_classes=2,
                    sites=4,
                    classes=2,
                    L1=1,
                    L2=1,
                )
            ],
        )
        self.assertEqual(items['first']['parent_calls'], ['Inherited#use()void'])
        self.assertEqual(items['second']['unresolved'], {'unresolved-call': 1})
        self.assertEqual(items['first']['unresolved'], {})
        self.assertRaises(Rejected, survey.analyze, items, [edge], {})
        self.assertRaises(Rejected, survey.ancestry, 'first', dict(first='second', second='first'))

    def test_no_implicit_permission(self):
        flags = dict(
            pending=['distribution-scope-and-compatibility'],
            notice='review',
            source_review=['check'],
            inspection='pinned-local-only',
            translation='HOLD',
        )
        item = dict(sha256='a')
        evidence = dict(
            item,
            redistribution='HOLD',
            markers=['GPL-3.0-or-later'],
            claims=['declared'],
            copyright_lines=[1],
            review=flags,
        )
        self.assertEqual(survey.review(item, evidence, 'a')['decision'], 'needs-method-review')
        self.assertEqual(survey.review(item, dict(evidence, claims=[]), 'a')['decision'], 'rights-hold')
        self.assertRaises(Rejected, survey.review, item, evidence, 'b')
        self.assertRaises(Rejected, survey.review, item, dict(evidence, redistribution='ALLOW'), 'a')
        base = dict(
            rights=dict(decision='needs-method-review'),
            level='L1',
            api_surface=[],
            parent_calls=[],
            branches=2,
            scope=None,
        )
        records = [('B', base), ('A', base), ('C', dict(base, level='L4', scope='prior'))]
        self.assertEqual([k for k, _ in sorted(records, key=survey.priority)], ['C', 'A', 'B'])


class Feature(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        tmp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(tmp.cleanup)
        cls.root = Path(tmp.name)
        cls.file = ROOT / 'tests/fixtures/fixture/Signals.java'
        subprocess.run(
            [
                'javac',
                '-Xlint:all',
                '-Werror',
                '-proc:none',
                '-encoding',
                'UTF-8',
                '-d',
                tmp.name,
                ROOT / 'tools/m0/lab/Translate.java',
                cls.file,
            ],
            check=True,
            timeout=60,
        )
        cls.compiler, cls.observer = build(cls.root)
        cls.java = ['java', '-Djd2j.typed=true', '-Djd2j.features=true', '-cp', tmp.name]
        cls.source = dict(
            repository='local',
            revision='r1',
            file=cls.file.relative_to(ROOT).as_posix(),
            sha256=sha256(cls.file.read_bytes()).hexdigest(),
            license='LicenseRef-Project',
            copyright='JD-2J contributors',
        )

    def resolve(self, entry):
        proc = subprocess.run(
            [*self.java, 'Translate', self.file, self.root, 'r1', 'fixture.Signals', entry],
            capture_output=True,
            timeout=30,
        )
        if proc.returncode:
            raise diagnose(proc.stderr)
        return proc.stdout

    def test_regex_semantics(self):
        for pattern in (
            'x$',
            r'x\v',
            r'x\V',
            r'x\h',
            r'\R',
            r'\Z',
            '[a[b]]',
            '[a&&b]',
            '(?U)a+',
            r'(a)\1',
            r'\123',
            r'\Qabc',
        ):
            translator = feature.Feature(None, {(pattern, 34)})
            with self.subTest(pattern=pattern), self.assertRaisesRegex(Rejected, 'semantic_mismatch at 3:8'):
                translator.regex(['STRING_LITERAL', '3:8'], pattern, 34)

    def test_internal_subject(self):
        path = self.root / 'Signals.java'
        path.write_bytes(
            self.file.read_bytes().replace(
                b'if (value.matches("doc-[0-9]{2}"))',
                'String local = "K"; if (local.matches("(?i)k"))'.encode(),
            )
        )
        args = [*self.java[1:], 'Translate', path, self.root, 'r1', 'fixture.Signals', 'getURLTitle']
        tree = subprocess.check_output([self.java[0], *args], timeout=30)
        self.assertIn('K'.encode(), tree)
        for encoding in ('US-ASCII', 'windows-1252', 'UTF-8'):
            with self.subTest(encoding=encoding):
                self.assertEqual(
                    subprocess.check_output([self.java[0], '-Dstdout.encoding=' + encoding, *args], timeout=30),
                    tree,
                )
        source = path.read_bytes()
        with self.assertRaisesRegex(Rejected, 'semantic_mismatch at 6:'):
            feature.translate(
                tree,
                source,
                dict(self.source, sha256=sha256(source).hexdigest()),
                ['https://fixture.invalid'],
                'demo',
                'getURLTitle',
                'hoster',
                [('(?i)k', 0)],
            )

    def test_unsupported_java_regex(self):
        path = self.root / 'Signals.java'
        path.write_bytes(self.file.read_bytes().replace(b'doc-[0-9]{2}', b'doc-[0-9]++'))
        tree = subprocess.check_output(
            [*self.java, 'Translate', path, self.root, 'r1', 'fixture.Signals', 'getURLTitle'],
            timeout=30,
        )
        source = path.read_bytes()
        item = dict(
            source=dict(self.source, sha256=sha256(source).hexdigest()),
            entry='getURLTitle',
            kind='hoster',
            origins=['https://fixture.invalid'],
            registered=None,
            patterns=[('doc-[0-9]++', 0)],
        )
        original = dict(requests=[], scalar=dict(kind='null', value=''))
        prepared = source, tree, [original], [[]], [[]]
        result = cohort.compare(item, prepared, self.root, [self.compiler, self.observer])
        self.assertEqual(result['conversion'], 'refused')
        self.assertEqual(result['reason'], 'semantic_mismatch')
        self.assertRegex(result['position'], r'^[1-9]\d*:[1-9]\d*$')
        self.assertEqual(result['variants']['dsl'][0]['status'], 'not-run')

    def test_two_backends(self):
        url = 'https://fixture.invalid'
        pattern = [('doc-[0-9]{2}', 0)]
        for name, flags, tests in [
            (
                'getURLTitle',
                pattern,
                [['title', 'doc-17'], ['title', 'pre-doc-17'], ['title'], ['title', '']],
            ),
            ('generateContentURL', [], [['build', url, 'east', '8'], ['build', url, 'west']]),
        ]:
            tree = self.resolve(name)
            self.assertEqual(tree, self.resolve(name))
            values = (tree, self.file.read_bytes(), self.source, [url], 'demo', name, 'hoster')
            if flags:
                self.assertRaisesRegex(Rejected, 'unreviewed_pattern', feature.translate, *values)
            self.assertRaisesRegex(Rejected, 'source_mismatch', feature.translate, tree, b'', *values[2:])
            program, _ = feature.translate(*values, patterns=flags)
            raw, dsl, _ = generate(self.compiler, program)
            for runtime, document in [('dsl', dsl), ('wasm', wasm(self.compiler, raw))]:
                for args in tests:
                    java = subprocess.check_output(
                        [*self.java, 'fixture.Signals', *args], timeout=15
                    ).decode()
                    argv = (
                        args[1:]
                        if name == 'getURLTitle'
                        else [url, args[3] if len(args) == 4 else None, args[2]]
                    )
                    text = {f'arg{i}': s for i, s in enumerate(argv) if s is not None}
                    packet = dict(
                        request=dict(api='1.0', method='check_availability', url=url + '/run'),
                        input=dict(text=text),
                        replay=dict(clock_ms=946684800000, steps=[]),
                    )
                    packet[runtime] = b64encode(document).decode()
                    observed = json.loads(invoke(self.observer, packet, '-feature'))
                    self.assertEqual(observed['requests'], [])
                    self.assertNotIn('plan', observed['result'])
                    self.assertEqual(
                        observed['scalar'], dict(kind=java.partition('=')[0], value=java.partition('=')[2])
                    )
                    for opts in [(), ('-native-replay',)]:
                        self.assertRaises(Rejected, invoke, self.observer, packet, *opts)
