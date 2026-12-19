import json
import subprocess
import tempfile
import unittest
from collections import Counter
from pathlib import Path

from tools.m0.lab.evaluate import Runtime, validate
from tools.m0.report import analyze, classify, impact, index, rows


class Analysis(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        tmp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(tmp.cleanup)
        cls.root = Path(tmp.name)
        cls.compiler = ['java', '-cp', tmp.name]
        subprocess.run(
            [
                'javac',
                '-proc:none',
                '-Xlint:all',
                '-Werror',
                '-d',
                tmp.name,
                'tools/m0/lab/Analyze.java',
                'tools/m0/lab/Translate.java',
                'tools/dependency-analysis/PluginCandidates.java',
            ],
            check=True,
        )

    def test_candidates_then_syntax_error(self):
        src = self.root / 'candidates'
        hosts = src / 'jd/plugins/hoster'
        hosts.mkdir(parents=True)
        links = src / 'jd/plugins/decrypter'
        links.mkdir()
        sample = hosts / 'Sample.java'
        sample.write_text("""package jd.plugins.hoster;
@HostPlugin class Sample { static { System.exit(2); } }
@HostPlugin abstract class Base {}
class Helper { String text = "@HostPlugin"; }
""")
        (links / 'Links.java').write_text(
            'package jd.plugins.decrypter; @jd.plugins.DecrypterPlugin class Links {}'
        )
        command = [*self.compiler, 'PluginCandidates', src]
        actual = subprocess.run(command, check=True, capture_output=True, text=True)
        self.assertEqual(
            actual.stdout.splitlines(),
            [
                'kind\tstatus\tclass\tfile',
                'DecrypterPlugin\tcandidate\tjd.plugins.decrypter.Links\tjd/plugins/decrypter/Links.java',
                'HostPlugin\tabstract\tjd.plugins.hoster.Base\tjd/plugins/hoster/Sample.java',
                'HostPlugin\tcandidate\tjd.plugins.hoster.Sample\tjd/plugins/hoster/Sample.java',
                'HostPlugin\tunmarked\tjd.plugins.hoster.Helper\tjd/plugins/hoster/Sample.java',
            ],
        )
        sample.write_text(sample.read_text() + 'class Broken {\n')
        error = subprocess.run(command, capture_output=True)
        self.assertNotEqual(error.returncode, 0)
        self.assertIn(b'Parse failed', error.stderr)
        self.assertEqual(error.stdout, b'')

    def test_resolution_overloads_and_comments(self):
        src = self.root / 'src'
        hosts = src / 'jd/plugins/hoster'
        hosts.mkdir(parents=True)
        (src / 'jd/plugins/decrypter').mkdir()
        (hosts / 'Demo.java').write_text("""package jd.plugins.hoster;
class Demo {
    void visit() {
        A.run(2);
        A.run("text");
        B.run(2);
        // B.run(3);
        String s = "A.run(1)";
    }
}
class A { static void run(int i) {} static void run(String s) {} }
class B { static void run(int i) {} }
class Lost { void visit() { Absent.invoke(); } }
""")
        subprocess.run([*self.compiler, 'Analyze', src, self.root, self.root], check=True)
        nodes = index(rows(self.root / 'nodes.tsv'))
        edges = list(rows(self.root / 'edges.tsv'))
        counts, tags, _, _, metrics, symbols = analyze(edges, set(nodes), nodes)
        self.assertEqual(set(symbols), set(nodes) | {edge['target'] for edge in edges})
        self.assertEqual(symbols['java.lang.String']['role'], 'external')
        self.assertEqual(symbols['java.lang.String']['kind'], 'CLASS')
        self.assertEqual(symbols['jd.plugins.hoster.A']['role'], 'declaration')
        self.assertTrue(all(item['position'] for item in symbols.values()))
        self.assertTrue(any(item.get('reason') for item in symbols.values()))
        altered = dict(next(e for e in edges if e['target'] == 'java.lang.String'), target_kind='INTERFACE')
        with self.assertRaisesRegex(ValueError, 'inconsistent target kind'):
            analyze([*edges, altered], set(nodes), nodes)
        self.assertEqual(counts['call'], 3)
        self.assertIn('unresolved', tags['jd.plugins.hoster.Lost'])
        self.assertTrue(list(rows(self.root / 'errors.tsv')))
        for key, line in (('A#run(int)void', 4), ('A#run(java.lang.String)void', 5), ('B#run(int)void', 6)):
            m = metrics['api:jd.plugins.hoster.' + key]
            self.assertEqual((m['sites'], m['classes']), (1, 1))
            self.assertIn(f':{line}:', m['sample'])

    def test_interface_and_class_inheritance(self):
        src = self.root / 'inheritance'
        hosts = src / 'jd/plugins/hoster'
        hosts.mkdir(parents=True)
        (src / 'jd/plugins/decrypter').mkdir()
        (hosts / 'Types.java').write_text("""package jd.plugins.hoster;
interface Parent<T> {}
interface Marker {}
interface Child extends Parent<String>, Marker {}
class Outer { interface Nested {} }
class Base implements Child, Outer.Nested {}
class Sub extends Base {}
class Unknown implements Missing {}
""")
        subprocess.run([*self.compiler, 'Analyze', src, src, self.root], check=True)
        nodes = index(rows(src / 'nodes.tsv'))
        counts, tags, parents, _, _, _ = analyze(rows(src / 'edges.tsv'), set(nodes), nodes)
        prefix = 'jd.plugins.hoster.'
        self.assertEqual((counts['extends'], counts['implements'], counts['unresolved-implements']), (3, 2, 1))
        for name in ('Parent', 'Marker'):
            self.assertEqual(impact(parents, prefix + name), {prefix + n for n in ('Child', 'Base', 'Sub')})
        self.assertEqual(parents[prefix + 'Outer.Nested'], {prefix + 'Base'})
        self.assertFalse(parents.get(prefix + 'Outer'))
        self.assertIn('unresolved', tags[prefix + 'Unknown'])

    def test_cycles_missing_and_precedence(self):
        reverse = {'A': {'B'}, 'B': {'A', 'C'}}
        self.assertEqual(impact(reverse, 'A'), {'B', 'C'})
        self.assertEqual(impact(reverse, 'missing'), set())
        signals = [set(), {'account'}, {'crypto'}, {'loading', 'crypto'}, {'unresolved', 'gui'}]
        self.assertEqual(
            Counter(classify(True, 4, tags)[0] for tags in signals), Counter(['L1', 'L2', 'L3', 'L4', 'L5'])
        )
        self.assertEqual(classify(False, 0, set())[0], 'L5')

    def compile_case(self, body):
        source = self.root / 'Example.java'
        source.write_text('package sample;\nclass Example { String map(String input) {\n' + body + '\n}}\n')
        return subprocess.run(
            [*self.compiler, 'Translate', source, self.root, 'r1', 'sample.Example', 'map'], capture_output=True
        )

    def test_translation_roundtrip(self):
        example = 'return input.replace("in", "out");'
        first, second = self.compile_case(example), self.compile_case(example)
        self.assertEqual((first.returncode, second.returncode), (0, 0), first.stderr)
        self.assertEqual(first.stdout, second.stdout)
        version, revision, name, digest, entries = json.loads(first.stdout)
        self.assertEqual((version, revision, name, len(digest)), ('m0.1', 'r1', 'sample.Example', 64))
        _, params, body = entries[0]
        validate(body, scope=set(params))
        self.assertEqual(Runtime({}, 0).execute((params, body), 'in/in'), 'out/out')

    def test_no_guessing(self):
        for statement, reason in [
            ('return input.trim();', 'unsupported API'),
            ('return input.replace("", ".");', 'semantic mismatch: replace needle'),
            ('return input.replace(input, ".");', 'semantic mismatch: replace needle'),
            ('return input.replace("in", null);', 'semantic mismatch: replacement'),
            (r'return input.replace("\uD83D", ".");', 'semantic mismatch: unpaired surrogate'),
            ('String dllink = input; dllink = "other"; return dllink;', 'unsupported assignment'),
            ('String dllink = input; return dllink = "other";', 'unsupported assignment'),
            ('if (input == "a") return "b"; return input;', 'semantic mismatch: equality'),
            ('return Missing.map(input);', 'unresolved input'),
            ('return input.replaceAll("(?=x)", "y");', 'semantic mismatch: regex'),
            ('return input + 2;', 'semantic mismatch: string concatenation'),
            ('while(input == null) {} return input;', 'unsupported syntax'),
        ]:
            with self.subTest(statement=statement):
                attempt = self.compile_case(statement)
                self.assertNotEqual(attempt.returncode, 0)
                self.assertEqual(attempt.stdout, b'')
                self.assertRegex(attempt.stderr.decode(), reason + r'.* at 3:\d+')

    def test_constant_qualifier_cannot_drop_a_call(self):
        source = self.root / 'LinkStatus.java'
        source.write_text("""package jd.plugins;
class LinkStatus {
    static final int ERROR_FILE_NOT_FOUND = 3;
    static LinkStatus prepare() { throw new IllegalStateException(); }
    int map() { return prepare().ERROR_FILE_NOT_FOUND; }
}
""")
        result = subprocess.run(
            [*self.compiler, 'Translate', source, self.root, 'r1', 'jd.plugins.LinkStatus', 'map'],
            capture_output=True,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, b'')
        self.assertIn(b'unsupported constant qualifier at 5:', result.stderr)

    def test_other_property_receiver_is_not_the_link(self):
        package = self.root / 'jd/config'
        package.mkdir(parents=True)
        (package / 'Property.java').write_text(
            'package jd.config; public class Property { public String getStringProperty(String k,String v){return v;} }'
        )
        source = self.root / 'Other.java'
        source.write_text(
            'package sample; class Other { String map(String input, jd.config.Property other){\n'
            'return other.getStringProperty("key",input); }}'
        )
        result = subprocess.run(
            [*self.compiler, 'Translate', source, self.root, 'r1', 'sample.Other', 'map'], capture_output=True
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, b'')
        self.assertIn(b'unsupported property receiver at 2:', result.stderr)
