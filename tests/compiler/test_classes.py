"""A Java oracle and two Java-free runtimes execute the same authored class contracts."""

from base64 import b64encode
from copy import deepcopy
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from compiler import classes, driver
from compiler.classes import CASES, URL
from compiler.lower import Rejected, emit

SOURCE = 'tests/fixtures/fixture/ClassOracle.java'


def program(kind):
    def op(operation, typ='void', *args, **kwargs):
        return emit((None, '1:1'), operation, typ, *args, **kwargs)

    url = op('input', 'string')
    page = op('let', 'void', op('http.get', 'string', url), name='page')
    ok = op('eq', 'bool', op('http.status', 'i32'), op('i32', 'i32', text='200'))

    def extract(key, pattern):
        return op('regex', 'string', op('var', 'string', name='page'),
                  op('text', 'string', text=f'(?:^|;){key}=({pattern});'))

    def link(key):
        return op('resolve', 'string', url, extract(key, '[.][.]/data/[a-z]+'))

    filename = extract('name', '[a-z]+[.]bin')
    if kind == 'hoster':
        features = ['download', 'http', 'metadata']
        bodies = dict(
            fetch_metadata=[op('filename', 'void', filename), op('size', 'void', op('i64', 'i64', text='4096'))],
            prepare_download=[op('download', 'void', link('path'), filename)],
        )
    else:
        features = ['http', 'links']
        bodies = dict(crawl_links=[op('link', 'void', link(key)) for key in ('path', 'alt')])
    functions = [
        dict(method=method, body=[page, op('if', 'void', ok, body=body, **{'else': [op('fail', name='unavailable')]})])
        for method, body in bodies.items()
    ]
    manifest = dict(
        schema='1.0', api='1.0', id='fixture-' + kind, version='1.0.0', kind=kind, runtime='dsl',
        methods=list(bodies), pattern=r'https://files\.example/item/[a-z]+',
        source=dict(repository='local', revision='1', file=SOURCE, sha256=sha256((driver.ROOT / SOURCE).read_bytes()).hexdigest(),
                    license='LicenseRef-Project', copyright='JD-2J contributors'),
        permissions=dict(origins=['https://files.example'], features=features),
        limits=dict(memory_bytes=8388608, requests=1, response_bytes=4096, steps=128, millis=2000),
    )
    return dict(schema='1.0', manifest=manifest, functions=functions)


class ClassComparison(unittest.TestCase):
    def test_java_free_classes(self):
        with tempfile.TemporaryDirectory() as temp:
            work = Path(temp)
            probe = work / ('classprobe.exe' if os.name == 'nt' else 'classprobe')
            subprocess.run(['javac', '-encoding', 'UTF-8', '-proc:none', '-Xlint:all', '-Werror',
                            '-d', work, driver.ROOT / SOURCE], check=True, timeout=60)
            subprocess.run(['go', 'build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-o', probe,
                            './tests/classprobe'], cwd=driver.ROOT, check=True, timeout=300)
            compiler, _ = driver.build(work)
            empty = work / 'empty'
            empty.mkdir()
            env = dict(os.environ, PATH=str(empty), JAVA_HOME='')
            for kind, cases in CASES.items():
                source = program(kind)
                raw, dsl, _ = driver.generate(compiler, source)
                binaries = dict(dsl=dsl, wasm=driver.wasm(compiler, raw))
                reports = {
                    'java': dict(kind=kind, runtime='java', module=source['manifest']['source']['sha256'],
                                 features=[], cases={})
                }
                for runtime, binary in binaries.items():
                    reports[runtime] = dict(kind=kind, runtime=runtime, module=sha256(binary).hexdigest(),
                                            features=source['manifest']['permissions']['features'], cases={})
                for name, pages in cases.items():
                    command = ['java', '-cp', work, 'fixture.ClassOracle', kind, URL]
                    command.extend(str(v) for pair in pages for v in pair)
                    java = json.loads(subprocess.check_output(command, timeout=20))
                    inputs = [dict(Status=code, Body=text) for code, text in pages]
                    reports['java']['cases'][name] = dict(url=URL, pages=inputs, trace=java)
                    for runtime, binary in binaries.items():
                        message = dict(Runtime=runtime, Module=b64encode(binary).decode(), URL=URL,
                                       Pages=inputs)
                        with self.subTest(kind=kind, scenario=name, runtime=runtime):
                            output = subprocess.check_output([probe], input=json.dumps(message).encode(),
                                                             env=env, timeout=20)
                            actual = json.loads(output)
                            report = reports[runtime]
                            trace = actual.pop('Trace')
                            self.assertEqual(actual, dict(Kind=kind, Runtime=runtime, Digest=report['module'],
                                                          Features=report['features']))
                            report['cases'][name] = dict(url=URL, pages=inputs, trace=trace)
                            self.assertEqual(trace, java)
                pins = json.loads((driver.ROOT / 'docs/verification/data/classes.json').read_bytes())['synthetic'][kind]
                self.assertEqual(classes.compare(kind, reports, expected=pins), 'matched')
                self.check_failures(kind, reports, pins)

    def check_failures(self, kind, reports, pins):
        def assess(changed):
            fresh = {rt: classes.digest(r) for rt, r in changed.items()}
            return classes.compare(kind, changed, expected=fresh)

        for scenario in ('missing', 'changed'):
            invalid = deepcopy(reports)
            for report in invalid.values():
                report['cases'][scenario]['pages'] = report['cases']['ready']['pages']
            self.assertRaisesRegex(Rejected, 'mixed_class_cases', assess, invalid)
        invalid = deepcopy(reports)
        invalid['dsl']['cases']['ready']['trace'].pop()
        self.assertRaisesRegex(Rejected, 'incomplete_trace', assess, invalid)
        invalid = deepcopy(reports)
        field = 'metadata' if kind == 'hoster' else 'links'
        for report in invalid.values():
            report['cases']['ready']['trace'][0]['Result'] = {field: {'value': 1}}
        self.assertRaisesRegex(Rejected, 'invalid_reference', assess, invalid)
        for missing in reports:
            partial = {k: v for k, v in reports.items() if k != missing}
            self.assertRaisesRegex(Rejected, 'missing_runtime', assess, partial)
        for rt in reports:
            changed = deepcopy(reports)
            del changed[rt]['cases']['missing']
            self.assertRaisesRegex(Rejected, 'changed_class_receipt', assess, changed)
        changed = deepcopy(reports)
        changed['dsl']['cases']['missing']['trace'][0]['Result'] = dict(api='1.0')
        self.assertRaisesRegex(Rejected, 'changed_class_receipt', classes.compare, kind, changed, expected=pins)
        self.assertEqual(assess(changed), 'different')
        changed = deepcopy(reports)
        changed['dsl']['cases']['ready']['pages'] = []
        self.assertRaisesRegex(Rejected, 'mixed_class_cases', assess, changed)
        changed = deepcopy(reports)
        changed['wasm']['kind'] = 'other'
        self.assertRaisesRegex(Rejected, 'changed_class_receipt', assess, changed)
        changed = deepcopy(reports)
        changed['wasm']['features'].append('session')
        self.assertEqual(assess(changed), 'unsupported')
        changed = deepcopy(reports)
        changed['wasm']['cases']['ready']['trace'][0].update(Error='unsupported', Result=None)
        self.assertEqual(assess(changed), 'unsupported')
        changed = deepcopy(reports)
        changed['java']['cases']['ready']['trace'][0]['Result'] = dict(api='1.0')
        self.assertRaisesRegex(Rejected, 'invalid_reference', assess, changed)
        changed = deepcopy(reports)
        trace = changed['dsl']['cases']['ready']['trace']
        if kind == 'hoster':
            trace.reverse()
        else:
            trace[0]['Result']['links'].reverse()
        self.assertEqual(assess(changed), 'different')
