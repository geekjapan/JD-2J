import json
from base64 import b64encode
from hashlib import sha256
from pathlib import Path
import subprocess
import tempfile
import unittest

from compiler import lab, batch, review
from compiler.driver import ROOT, build, diagnose, generate, invoke, wasm
from compiler.lower import Rejected, translate


class Pipeline(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        tmp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(tmp.cleanup)
        cls.root = Path(tmp.name)
        cls.file = ROOT / 'tests/fixtures/fixture/Local.java'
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
        cls.java = ['java', '-Djd2j.typed=true', '-cp', tmp.name]

    def resolve(self, file, owner='fixture.Local'):
        proc = subprocess.run(
            [*self.java, 'Translate', file, self.root, 'r1', owner, 'normalize'],
            capture_output=True,
            timeout=30,
        )
        if proc.returncode:
            self.assertNotIn(str(file).encode(), proc.stderr)
            self.assertNotIn(b'Exception', proc.stderr)
            self.assertNotIn(b'Translate.java', proc.stderr)
            raise diagnose(proc.stderr)
        return proc.stdout

    def test_typed_java_to_dsl(self):
        data = self.file.read_bytes()
        ast = self.resolve(self.file)
        self.assertEqual(ast, self.resolve(self.file))
        source = dict(
            repository='local',
            revision='r1',
            file='tests/fixtures/fixture/Local.java',
            sha256=sha256(data).hexdigest(),
            license='LicenseRef-Project',
            copyright='JD-2J contributors',
        )
        config = (source, ['https://files.example'], r'https://files\.example/old/.*', 'original-example')
        program, report = translate(ast, data, *config)
        self.assertEqual(len(report['branches']), 1)
        self.assertEqual(len(report['methods'][0]['dependencies']), 1)
        raw, dsl, folds = generate(self.compiler, program)
        module = wasm(self.compiler, raw)
        self.assertEqual(len(folds), 2)
        obj = json.loads(raw)
        self.assertEqual(obj['manifest']['source'], source)
        self.assertEqual(obj['functions'][0]['body'][0]['at']['line'], 5)
        self.assertEqual(folds[0]['at']['line'], 6)
        self.assertEqual(folds[0]['inputs'][1]['line'], 6)
        self.assertEqual(obj['functions'][0]['body'][1]['args'][0]['args'][0]['args'][0]['text'], '-2')
        states = {}
        for name, url in [
            ('plain', 'https://files.example/old/discarda'),
            ('encoded', 'https://files.example/old/%E3%81%82/old/b'),
        ]:
            java = subprocess.check_output([*self.java, 'fixture.Local', url], timeout=15).decode().strip()
            payload = dict(
                dsl=b64encode(dsl).decode(),
                request=dict(api='1.0', url=url, method='normalize_url'),
                replay=dict(clock_ms=946684800000, steps=[]),
            )
            observed = json.loads(invoke(self.observer, payload))
            self.assertEqual(observed['result'], dict(api='1.0', url=java, status='ok'))
            self.assertEqual(observed['requests'], [])
            self.assertNotIn('candidate', observed)
            dual = dict(payload, wasm=b64encode(module).decode())
            with self.assertRaisesRegex(Rejected, 'invalid'):
                invoke(self.observer, dual)
            del dual['dsl']
            self.assertEqual(observed, json.loads(invoke(self.observer, dual)))
            dual['wasm'] = b64encode(module[:-1]).decode()
            with self.assertRaisesRegex(Rejected, '^load_'):
                invoke(self.observer, dual)
            payload['replay']['steps'].append(dict(url=url, code=200))
            with self.assertRaisesRegex(Rejected, '^different_requests$'):
                invoke(self.observer, payload)
            states[name] = dict(status='equal', differences=[])
        for runtime, payload in [('dsl', dsl), ('wasm', module)]:
            manifest = obj['manifest']
            artifact = dict(
                version=manifest['version'],
                api=manifest['api'],
                hashes={runtime: sha256(payload).hexdigest()},
                manifest=dict(manifest, runtime=runtime),
            )
            record = dict(
                source=dict(sha256=source['sha256'], revision=1),
                scope=dict(cases=sorted(states), feature='normalize_url'),
                variants={runtime: batch.assessment(artifact, None, states)},
                redistribution='ALLOW',
                full_class='verified',
                gaps=[],
            )
            head = '1' * 40
            proof = review.fingerprint(manifest['id'], runtime, head, record, payload)
            simulated = review.Approval(
                proof,
                1,
                'author',
                'reviewer',
                frozenset({'windows', 'macos', 'linux'}),
                frozenset({'plain', 'encoded'}),
                'ALLOW',
                True,
            )
            self.assertIsNone(
                review.select(
                    None, manifest['id'], runtime, head, record, payload, simulated, inspector=self.observer
                )
            )
            with self.assertRaisesRegex(Rejected, 'unknown_version'):
                invoke(self.observer, payload, '-check-' + runtime)
        with self.assertRaisesRegex(Rejected, 'source_mismatch'):
            translate(ast, data + b' ', *config)
        obj['functions'][0]['body'][0]['op'] = 'command'
        del obj['functions'][0]['body'][0]['name']
        with self.assertRaisesRegex(Rejected, 'unsupported at 5:'):
            generate(self.compiler, obj)

    def test_live_observation_differences(self):
        src = self.file.read_bytes()
        source = dict(
            repository='local',
            revision='r1',
            file='tests/fixtures/fixture/Local.java',
            sha256=sha256(src).hexdigest(),
            license='LicenseRef-Project',
            copyright='JD-2J contributors',
        )
        program, _ = translate(
            self.resolve(self.file),
            src,
            source,
            ['https://files.example'],
            r'https://files\.example/old/.*',
            'local-difference',
        )
        program['manifest'].update(kind='hoster', methods=['fetch_metadata'])
        program['manifest']['permissions']['features'] = ['metadata']
        fn = program['functions'][0]
        fn['method'] = 'fetch_metadata'
        at = dict(line=5, column=1)
        mark = dict(op='available', type='void', at=at)
        candidate = dict(op='candidate', type='void', at=at, args=[dict(op='input', type='string', at=at)])

        def observe(*body):
            fn['body'] = body
            _, dsl, _ = generate(self.compiler, program)
            payload = dict(
                dsl=b64encode(dsl).decode(),
                request=dict(api='1.0', url='https://files.example/old/a', method='fetch_metadata'),
                input=dict(name='a.bin', size=1),
                replay=dict(clock_ms=946684800000, steps=[]),
            )
            return dict(metadata=lab.convert('host', json.loads(invoke(self.observer, payload))))

        key = dict(op='text', type='string', text='absent', at=at)
        optional = dict(op='property.text', type='optional', args=[key], at=at)
        required = dict(op='required', type='string', args=[optional], at=at)
        with self.assertRaisesRegex(Rejected, '^runtime_unsupported$'):
            observe(dict(op='filename', type='void', at=at, args=[required]))
        success = observe(mark, candidate)
        for actual, fields in [
            (observe(mark), ['plan']),
            (observe(candidate), ['available']),
            (observe(dict(op='not.found', type='void', at=at)), ['available', 'error', 'plan']),
        ]:
            self.assertEqual(lab.differential.compare(success, actual, metadata=True)['metadata'], fields)
        absent = dict(op='not.found', type='void', at=at)
        change = dict(
            op='filename', type='void', at=at, args=[dict(op='text', type='string', text='other.bin', at=at)]
        )
        left, right = observe(absent), observe(change, absent)
        self.assertIsNone(right['metadata']['plan'])
        self.assertEqual(lab.differential.compare(left, right, metadata=True)['metadata'], ['metadata'])

    def test_abstract_method(self):
        file = self.root / 'Abstract.java'
        file.write_text(
            'package fixture;\nabstract class Abstract {\nabstract String normalize(String v);\n}'
        )
        with self.assertRaisesRegex(Rejected, 'unsupported_syntax at 3:'):
            self.resolve(file, 'fixture.Abstract')

    def test_nonportable_java(self):
        file = self.root / 'Bad.java'
        samples = [
            ('return Unknown.call(v);', 'unresolved_dependency'),
            ('return v.replace(,);', 'unsupported_syntax'),
            ('return 42;', 'semantic_mismatch'),
            ('return v.toLowerCase();', 'unsupported_api'),
            ('return v.replaceAll("x","y");', 'semantic_mismatch'),
            ('if (v == "x") return "y"; return v;', 'semantic_mismatch'),
            ('while(v==null){} return v;', 'unsupported_syntax'),
            ('String unused; return v;', 'unsupported_syntax'),
            ('return v.replace("", "x");', 'semantic_mismatch'),
        ]
        for snippet, reason in samples:
            with self.subTest(reason=reason, snippet=snippet):
                file.write_text(
                    'package fixture;\nclass Bad { String normalize(String v){\n' + snippet + '\n}}\n',
                    encoding='utf-8',
                )
                with self.assertRaises(Rejected) as failure:
                    self.resolve(file, 'fixture.Bad')
                self.assertEqual(reason, failure.exception.reason)
                self.assertRegex(failure.exception.position, r'^3:[1-9]\d*$')
