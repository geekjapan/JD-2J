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
                    subprocess.check_output(
                        [self.java[0], '-Dstdout.encoding=' + encoding, *args], timeout=30
                    ),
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

    def regex_fixture(self, fixtures):
        return self.java_files({
            'org/appwork/utils/Regex.java': """
package org.appwork.utils;
import java.util.regex.*;
public class Regex {
    private final Matcher m;
    public Regex(String value, Pattern pattern) { m = pattern.matcher(value); }
    public String getMatch(int index) { return m.find() ? m.group(index + 1) : null; }
}
""",
            'jd/parser/Regex.java': """
package jd.parser;
public class Regex extends org.appwork.utils.Regex {
    public Regex(String value, String pattern) { super(value, java.util.regex.Pattern.compile(pattern, 34)); }
    public Regex(Object value, java.util.regex.Pattern pattern) { super((String) value, pattern); }
}
""",
            **fixtures,
        })

    def java_files(self, fixtures):
        files = []
        for path, text in fixtures.items():
            file = self.root / path
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_bytes(text.encode())
            files.append(file)
        return files

    def test_inherited_capture(self):
        files = self.regex_fixture({
            'jd/http/Browser.java': """
package jd.http;
public record Browser(String text) {
    public jd.parser.Regex getRegex(String expression) { return new jd.parser.Regex(text, expression); }
}
""",
            'jd/plugins/Plugin.java':
                'package jd.plugins; public class Plugin { protected jd.http.Browser br; }',
            'fixture/Reader.java': """package fixture;
import jd.http.Browser;
public class Reader extends jd.plugins.Plugin {
    protected String label(Browser page) {
        return page.getRegex("key=([a-z]+);").getMatch(0);
    }
}
""",
            'fixture/Child.java': """
package fixture;
public class Child extends Reader {
    public static void main(String[] args) {
        System.out.print(new Child().label(new jd.http.Browser(args[0])));
    }
}
""",
            'fixture/Changed.java': """
package fixture;
public class Changed extends Reader {
    protected String label(jd.http.Browser page) { return "changed"; }
}
""",
            'fixture/Overload.java': """
package fixture;
public class Overload extends Reader { protected String label(String text) { return text; } }
""",
        })
        subprocess.run(['javac', '-proc:none', '-d', self.root, *files], check=True, timeout=30)
        parent = files[-4]
        source = parent.read_bytes()
        digest = sha256(source).hexdigest()
        decl = dict(owner='fixture.Reader', entry='label', sha256=digest, position='4:5',
                    signature=feature.SIGNALS[feature.CAPTURE][0])

        def translate(receiver):
            return subprocess.run([
                *self.java, '-Djd2j.receiver=fixture.' + receiver, '-Djd2j.entry=4:5|' + decl['signature'],
                'Translate', parent, self.root, 'r1', decl['owner'], decl['entry'],
            ], capture_output=True, timeout=30)

        for receiver in ('Changed', 'Overload', 'Reader', 'Absent'):
            proc = translate(receiver)
            self.assertEqual(proc.returncode, 2)
            self.assertIn(b'unsupported method selection', proc.stderr)
            self.assertFalse(proc.stdout)
        result = translate('Child')
        self.assertEqual(result.returncode, 0, result.stderr)
        origin = 'https://fixture.invalid'
        meta = dict(self.source, file='fixture/Reader.java', sha256=digest)
        item = dict(source=meta, entry=feature.CAPTURE, kind='crawler', declaration=decl,
                    registered=None, patterns=[['key=([a-z]+);', 34]], origins=[origin], cases=[])
        refs, receipts, steps = [], [], []
        for text in ('key=birch;', 'KEY=ASH;', 'key=fir; key=yew;', 'key=oak', 'unknown'):
            case = dict(url=origin + '/page', args=[], page=dict(body=text, code=200))
            item['cases'].append(case)
            value = subprocess.check_output([*self.java, 'fixture.Child', text], timeout=15).decode()
            scalar = dict(kind='null', value='') if value == 'null' else dict(kind='text', value=value)
            refs.append(dict(requests=[['GET', '/page', False]], scalar=scalar))
            receipts.append([dict(code=200, sha256=sha256(text.encode()).hexdigest())])
            steps.append(cohort.restore(case, receipts[-1]))
        self.assertEqual([r['scalar']['value'] for r in refs], ['birch', 'ASH', 'fir', '', ''])
        prepared = source, result.stdout, refs, receipts, steps
        with tempfile.TemporaryDirectory() as tmp:
            report = cohort.compare(item, prepared, Path(tmp), [self.compiler, self.observer])
        for rt in ('dsl', 'wasm'):
            self.assertEqual([trial['status'] for trial in report['variants'][rt]], ['equal'] * 5)

        def lower(typed, declaration=decl):
            feature.translate(typed, source, meta, [origin], 'example', feature.CAPTURE, 'crawler',
                              [('key=([a-z]+);', 34)], declaration=declaration)

        ambient = source.replace(b'page.getRegex', b'br.getRegex')
        parent.write_bytes(ambient)
        field = translate('Child')
        self.assertEqual(field.returncode, 0, field.stderr)
        field_digest = sha256(ambient).hexdigest()
        with self.assertRaisesRegex(Rejected, 'semantic_mismatch'):
            feature.translate(
                field.stdout, ambient, dict(meta, sha256=field_digest), [origin], 'example',
                feature.CAPTURE, 'crawler', [('key=([a-z]+);', 34)], declaration=dict(decl, sha256=field_digest),
            )

        for key in decl:
            self.assertRaises(Rejected, lower, result.stdout, dict(decl, **{key: 'wrong'}))
        for change in ('branch', 'dependency', 'index', 'receiver'):
            tree = json.loads(result.stdout)
            method = tree[-1][0]
            capture = method[2][3][3]
            if change == 'dependency':
                method[-1].pop()
            elif change == 'index':
                capture[5][3] = 1
            elif change == 'receiver':
                capture[4][4][3] = 'this'
            else:
                method[2][3] = ['IF', '5:9', '', ['BOOLEAN_LITERAL', '5:9', 'boolean', True], method[2][3], None]
            self.assertRaises(Rejected, lower, json.dumps(tree).encode())

    def test_crawler_status_replay(self):
        files = self.java_files({
            'org/appwork/utils/net/httpconnection/HTTPConnection.java': """
package org.appwork.utils.net.httpconnection;
public interface HTTPConnection { int getResponseCode(); }
""",
            'jd/http/URLConnectionAdapter.java': """
package jd.http;
public interface URLConnectionAdapter extends org.appwork.utils.net.httpconnection.HTTPConnection {}
""",
            'jd/http/Browser.java': 'package jd.http; public record Browser(URLConnectionAdapter getHttpConnection) {}',
            'fixture/Availability.java': """
package fixture;
import jd.http.Browser;
public class Availability {
    static boolean isOffline(Browser page) {
        int status = page.getHttpConnection().getResponseCode();
        return status == 410 || status == 403;
    }
    public static void main(String[] args) {
        System.out.print(isOffline(new Browser(() -> Integer.parseInt(args[0]))));
    }
}
""",
        })
        subprocess.run(['javac', '-proc:none', '-d', self.root, *files], check=True, timeout=30)
        source = files[-1].read_bytes()
        typed = subprocess.check_output(
            [*self.java, 'Translate', files[-1], self.root, 'r1', 'fixture.Availability', 'isOffline'], timeout=30
        )
        origin = 'https://fixture.invalid'
        item = dict(
            source=dict(self.source, file='fixture/Availability.java', sha256=sha256(source).hexdigest()),
            entry='isOffline', kind='crawler', registered=None, patterns=[], origins=[origin], cases=[],
        )
        java, receipts, steps = [], [], []
        for code in (200, 403, 404, 410, 502):
            case = dict(url=origin + '/page', args=[], page=dict(body='test', code=code))
            item['cases'].append(case)
            result = subprocess.check_output([*self.java, 'fixture.Availability', str(code)], timeout=15).decode()
            self.assertEqual(result, 'true' if code in (403, 410) else 'false')
            java.append(dict(requests=[['GET', '/page', False]], scalar=dict(kind='bool', value=result)))
            receipts.append([dict(code=code, sha256=sha256(b'test').hexdigest())])
            steps.append(cohort.restore(case, receipts[-1]))
        prepared = source, typed, java, receipts, steps
        with tempfile.TemporaryDirectory() as tmp:
            report = cohort.compare(item, prepared, Path(tmp), [self.compiler, self.observer])
        self.assertEqual(report['conversion'], 'generated')
        for runtime in ('dsl', 'wasm'):
            self.assertEqual([trial['status'] for trial in report['variants'][runtime]], ['equal'] * 5)

    def test_resume_policy(self):
        self.check_account_policy('isResumeable')

    def test_chunk_policy(self):
        self.check_account_policy('getMaxChunks')

    def check_account_policy(self, entry):
        chunks = entry == 'getMaxChunks'
        account_stub = """
package jd.plugins;
public class Account {
    public enum AccountType { FREE, LIFETIME, PREMIUM, OTHER }
    private final AccountType category;
    public Account(AccountType category) { this.category = category; }
    %s
}
"""
        source = self.root / 'fixture/Policy.java'
        origin = 'https://fixture.invalid'

        def compile_policy(
            body, modifiers='', *, generic=False, getter='public AccountType getType() { return category; }',
        ):
            files = self.java_files({
                'jd/plugins/DownloadLink.java': 'package jd.plugins; public final class DownloadLink {}',
                'jd/plugins/Account.java': account_stub % getter,
            })
            declaration, account, instance = ('<T extends Account>', 'T', '<Account>') if generic else ('', 'Account', '')
            signature = f'int getMaxChunks({account} profile)' if chunks else (
                f'boolean isResumeable(DownloadLink file, {account} profile)'
            )
            args = 'value' if chunks else 'new DownloadLink(), value'
            source.write_bytes(f"""
package fixture;
import jd.plugins.*;
import jd.plugins.Account.AccountType;
class Policy{declaration} {{
    {modifiers} {signature} {{ {body} }}
    public static void main(String[] args) {{
        Account value = args[0].equals("GUEST") ? null : new Account(AccountType.valueOf(args[0]));
        System.out.print(new Policy{instance}().{entry}({args}));
    }}
}}
""".encode())
            subprocess.run(['javac', '-proc:none', '-d', self.root, *files, source], check=True, timeout=30)
            result = subprocess.run(
                [*self.java, 'Translate', source, self.root, 'r1', 'fixture.Policy', entry],
                capture_output=True, timeout=30,
            )
            if result.returncode:
                raise diagnose(result.stderr)
            meta = dict(self.source, file='fixture/Policy.java', sha256=sha256(source.read_bytes()).hexdigest())

            def convert(tree):
                return feature.translate(
                    tree, source.read_bytes(), meta, [origin], 'demo', entry, 'hoster'
                )[0]

            program = convert(result.stdout)
            for ref in ('jd.plugins.Account.unknown()boolean', None):
                tree = json.loads(result.stdout)
                deps = tree[4][0][-1]
                if ref:
                    deps.append(ref)
                    deps.sort()
                else:
                    deps.clear()
                with self.assertRaisesRegex(Rejected, 'unresolved_dependency'):
                    convert(json.dumps(tree).encode())
            for side in (4, 5):
                tree = json.loads(result.stdout)
                branch = tree[4][0][2][3]
                branch[side] = ['BLOCK', branch[side][1], '']
                with self.subTest(side=side), self.assertRaises(Rejected):
                    convert(json.dumps(tree).encode())
            tree = json.loads(result.stdout)
            condition = tree[4][0][2][3][3]
            if condition[0] == 'CONDITIONAL_OR':
                condition[4][4] = False
                with self.subTest(mixed=True), self.assertRaises(Rejected):
                    convert(json.dumps(tree).encode())
            invalid = [('BOOLEAN_LITERAL', 'boolean', True)] if chunks else [('INT_LITERAL', 'int', 1)]
            if chunks:
                invalid.extend(('INT_LITERAL', 'int', x) for x in (True, '1', 1.0, 2**31, -(2**31) - 1))
            for kind, typ, value in invalid:
                tree = json.loads(result.stdout)
                leaf = tree[4][0][2][3][4][3]
                leaf[:] = [kind, leaf[1], typ, value]
                with self.subTest(value=value), self.assertRaises(Rejected):
                    convert(json.dumps(tree).encode())
            return program

        guard = 'profile != null && profile.getType() == AccountType.LIFETIME'
        local = 'AccountType tag = profile != null ? profile.getType() : null; '
        examples = (
            ('if (' + guard + ') return -2147483648; else return 2147483647;',
             (2147483647, 2147483647, 2147483647, -2147483648)),
            (local + 'if (AccountType.FREE.equals(tag) || AccountType.LIFETIME.equals(tag)) '
             'return -6; else if (AccountType.PREMIUM.equals(tag)) return 0; else return 3;',
             (3, -6, 0, -6)),
        ) if chunks else (
            ('if (' + guard + ') return true; else return false;', (False, False, False, True)),
            ('if (' + guard + ') return true; else if (' + guard.replace('LIFETIME', 'FREE') +
             ') return true; else return false;', (False, True, False, True)),
            (local + 'if (AccountType.FREE.equals(tag) || AccountType.PREMIUM.equals(tag)) '
             'return false; else return true;', (True, False, False, True)),
        )
        for body, expected_values in examples:
            program = compile_policy(body)
            self.assertEqual(program['manifest']['permissions']['features'], ['metadata'])
            self.assertEqual(program['manifest']['limits']['requests'], 0)
            raw, dsl, _ = generate(self.compiler, program)
            modules = (('dsl', dsl), ('wasm', wasm(self.compiler, raw)))
            for mode, want in zip(('GUEST', 'FREE', 'PREMIUM', 'LIFETIME'), expected_values, strict=True):
                value = subprocess.check_output([*self.java, 'fixture.Policy', mode], timeout=15).decode()
                self.assertEqual(value, str(want).lower())
                case = dict(url=origin + ('/chunks' if chunks else '/resume'), args=[mode], page=None)
                expected = dict(requests=[], scalar=dict(kind='i32' if chunks else 'bool', value=value))
                for rt, artifact in modules:
                    packet = cohort.packet(program, case, [])
                    packet[rt] = b64encode(artifact).decode()
                    result = cohort.observe(self.observer, packet, entry, case, expected)
                    self.assertEqual(result['status'], 'equal', (mode, rt, result))
            for wrong in ('', 'OTHER', 'PREMIUM\n', 'free', None):
                for rt, artifact in modules:
                    packet = cohort.packet(program, case, [])
                    packet['input']['text'] = {} if wrong is None else {'arg0': wrong}
                    packet[rt] = b64encode(artifact).decode()
                    with self.subTest(mode=wrong, runtime=rt), self.assertRaisesRegex(Rejected, 'runtime_unsupported'):
                        invoke(self.observer, packet, '-feature')

            for rt, artifact in modules:
                packet = cohort.packet(program, dict(case, url=origin + '/elsewhere'), [])
                packet[rt] = b64encode(artifact).decode()
                with self.assertRaisesRegex(Rejected, 'runtime_denied'):
                    invoke(self.observer, packet, '-feature')

        literal, other = ('0', '1') if chunks else ('false', 'true')
        for tail in (f'return {literal};', f'if ({guard}) return {other}; else return {literal};'):
            with self.assertRaisesRegex(Rejected, 'unsupported_control_flow'):
                compile_policy(f'if ({guard}) return {literal}; else {tail}')
        with self.assertRaisesRegex(Rejected, 'limit'):
            compile_policy(f'if ({guard}) return {other}; else ' * 34 + f'return {literal};')

        legacy = subprocess.run(
            ['java', '-Djd2j.typed=true', '-cp', self.root, 'Translate', source, self.root,
             'r1', 'fixture.Policy', entry],
            capture_output=True, timeout=30,
        )
        self.assertEqual((legacy.returncode, legacy.stdout), (2, b''))
        self.assertIn(b'JD2J_REJECT unsupported', legacy.stderr)
        with self.assertRaises(Rejected):
            compile_policy(body, 'static')
        with self.subTest(generic=True), self.assertRaises(Rejected):
            compile_policy(body, generic=True)
        if chunks:
            for bad in (
                'return 2;', 'if (' + guard + ') return 1; return 2;',
                'if (' + guard + ') return 1 + 1; else return -2;',
                'if (' + guard + ') return Integer.MIN_VALUE; else return 0;',
                'if (' + guard + ') return (int) 7L; else return -2;',
                'if (profile.getType() == AccountType.FREE) return -1; else return 0;',
                'System.out.print("unexpected"); if (' + guard + ') return 1; else return 0;',
            ):
                with self.subTest(bad=bad), self.assertRaises(Rejected):
                    compile_policy(bad)
            return
        for bad in (
            'if (' + guard.replace('getType', '<String>getType') + ') return true; else return false;',
            local + 'if (AccountType.FREE.<String>equals(tag)) return true; else return false;',
            'if (' + guard + ') return true; return false;',
            'if (' + guard + ') return file != null; else return false;',
            'if (profile.getType() == AccountType.FREE) return true; else return false;',
            'if (' + guard.replace('LIFETIME', 'OTHER') + ') return true; else return false;',
            'System.out.print("unexpected"); if (' + guard + ') return false; else return true;',
            local + 'if (tag.equals(AccountType.FREE)) return true; else return false;',
            'if (' + guard.replace('!=', '==') + ') return true; else return false;',
        ):
            with self.subTest(bad=bad), self.assertRaises(Rejected):
                compile_policy(bad)

        for getter in (
            'public <T extends AccountType> T getType() { return null; }',
            'public static AccountType getType() { return AccountType.FREE; }',
        ):
            with self.subTest(getter=getter), self.assertRaisesRegex(Rejected, 'unsupported_api'):
                compile_policy('if (' + guard + ') return true; else return false;', getter=getter)

    def identifier_fixture(self):
        files = self.regex_fixture({
            'jd/plugins/DownloadLink.java': """
package jd.plugins;
public record DownloadLink(String getPluginPatternMatcher) {
    public void setUrlDownload(String value) {}
}
""",
        })
        code = """
package fixture;
import jd.plugins.DownloadLink;
import jd.parser.Regex;
import java.util.regex.Pattern;
public class Catalog {
    %s
    String getFID(DownloadLink link) {
        %s
    }
    public static void main(String[] args) {
        String id = new Catalog().getFID(new DownloadLink(args[0]));
        System.out.print(id == null ? "null" : "text=" + id);
    }
}
"""
        source = self.root / 'fixture/Catalog.java'
        source.parent.mkdir(exist_ok=True)

        def compile_method(method, approved, declarations=''):
            source.write_bytes((code % (declarations, method)).encode())
            subprocess.run(['javac', '-proc:none', '-d', self.root, *files, source], check=True, timeout=30)
            result = subprocess.run(
                [*self.java, 'Translate', source, self.root, 'r1', 'fixture.Catalog', 'getFID'],
                capture_output=True,
                timeout=30,
            )
            if result.returncode:
                raise diagnose(result.stderr)
            meta = dict(self.source, file='fixture/Catalog.java', sha256=sha256(source.read_bytes()).hexdigest())
            return feature.translate(
                result.stdout, source.read_bytes(), meta, ['https://fixture.invalid'], 'demo', 'getFID', 'hoster', approved
            )[0]

        return source, compile_method

    def check_identifiers(self, program, cases, denied=()):
        raw, dsl, _ = generate(self.compiler, program)
        binaries = (('dsl', dsl), ('wasm', wasm(self.compiler, raw)))
        for path, expected in cases:
            address = 'https://fixture.invalid/' + path
            java = subprocess.check_output([*self.java, 'fixture.Catalog', address], timeout=15).decode()
            self.assertEqual(java, expected)
            ref = dict(requests=[], scalar=dict(kind=java.partition('=')[0], value=java.partition('=')[2]))
            case = dict(url=address, args=[], page=None)
            for rt, doc in binaries:
                message = cohort.packet(program, case, [])
                message[rt] = b64encode(doc).decode()
                actual = cohort.observe(self.observer, message, 'getFID', case, ref)
                self.assertEqual(actual['status'], 'equal', (path, rt, actual))

        for ending in denied:
            case = dict(url='https://fixture.invalid/unit/42' + ending, args=[], page=None)
            for rt, doc in binaries:
                message = cohort.packet(program, case, [])
                message[rt] = b64encode(doc).decode()
                with self.subTest(ending=ending, runtime=rt), self.assertRaisesRegex(Rejected, 'runtime_denied'):
                    invoke(self.observer, message, '-feature')

    def test_identifier_end_anchor(self):
        _, compile_method = self.identifier_fixture()

        def capture(pattern):
            return 'return new Regex(link.getPluginPatternMatcher(), ' + json.dumps(pattern) + ').getMatch(0);'

        pattern = '/unit/([0-9]*)$'
        program = compile_method(capture(pattern), [(pattern, 34)])
        self.check_identifiers(program, (
            ('unit/42', 'text=42'), ('UNIT/7', 'text=7'), ('unit/', 'text='),
            ('unit/42/extra', 'null'), ('unit/42x', 'null'), ('other/42', 'null'),
        ), denied=('\n', '\r', '\r\n', '\u0085', '\u2028', '\u2029', ' ', 'é'))

        literal = r'/unit/([0-9]*)\$'
        old = compile_method(capture(literal), [(literal, 34)])
        self.assertEqual(old['manifest']['pattern'], r'https?://.+')
        self.check_identifiers(old, (('unit/42$', 'text=42'), ('unit/42', 'null'), ('unit/42$/more', 'text=42')))
        with self.assertRaisesRegex(Rejected, 'unreviewed_pattern'):
            compile_method(capture(pattern), [(pattern, 0)])
        for valid in (r'^/unit/([0-9]+)$', r'/unit/([^/|]+)$', r'(\^|\|)$', r'(\Q^|$\E)$', r'(a|b)$'):
            self.assertTrue(feature.end_anchored(valid), valid)
        for invalid in (
            '/unit/([0-9]+)$/', '/unit/([0-9]+)$$', '(?m)/unit/([0-9]+)$',
            '/unit/^([0-9]+)$', '/v/([0-9]+)|/u/([0-9]+)$',
        ):
            with self.subTest(pattern=invalid), self.assertRaisesRegex(Rejected, 'semantic_mismatch'):
                compile_method(capture(invalid), [(invalid, 34)])

    def test_identifier_fallback(self):
        source, compile_method = self.identifier_fixture()
        fallback = 'id = new Regex(link.getPluginPatternMatcher(), "/old/([0-9]+)/").getMatch(0);'
        patterns = [('/(item)/([a-z]*)/', 34), ('/old/([0-9]+)/', 34)]
        fields = """
    private static final Pattern FIRST = Pattern.compile("/(item)/([a-z]*)/", Pattern.CASE_INSENSITIVE);
    private static final Pattern OTHER = Pattern.compile("/old/([0-9]+)/");
"""
        compiled = [(patterns[0][0], 2), (patterns[1][0], 0)]
        early = 'if (id != null) { return id; } ' + fallback.replace('"/old/([0-9]+)/"', 'OTHER')

        def compile_case(body, approved=patterns, declarations='', result_expr='id'):
            first = 'FIRST' if declarations else '"/(item)/([a-z]*)/"'
            capture = f'new Regex(link.getPluginPatternMatcher(), {first}).getMatch(1)'
            method = f'return {capture};' if body is None else f'String id = {capture}; {body} return {result_expr};'
            return compile_method(method, approved, declarations)

        for body, reviewed, declarations, result_expr in (
            (None, compiled[:1], fields, 'id'),
            ('', patterns[:1], '', 'id'),
            ('if (id == null) { ' + fallback + ' }', patterns, '', 'id'),
            ('if (null != id) return id; ' + fallback, patterns, '', 'id'),
            (early, compiled, fields, 'id'),
            (
                'if (id != null) return id;',
                compiled,
                fields,
                'new Regex(link.getPluginPatternMatcher(), Catalog.OTHER).getMatch(0)',
            ),
        ):
            program = compile_case(body, reviewed, declarations, result_expr)
            if body:
                steps = program['functions'][0]['body']
                self.assertEqual([s['op'] for s in steps], ['let', 'if', 'observe.optional', 'return'])
                self.assertEqual(steps[1]['args'][0]['op'], 'is.null')
                self.assertEqual(steps[1]['body'][0]['args'][0]['op'], 'capture')
            self.check_identifiers(program, (
                ('item/Blue/old/42/', 'text=Blue'),
                ('item//old/42/', 'text='),
                ('old/42/', 'text=42' if body else 'null'),
                ('OLD/42/', 'text=42' if body and not declarations else 'null'),
                ('unmatched/', 'null'),
            ))

        legacy = subprocess.run(
            ['java', '-Djd2j.typed=true', '-cp', self.root, 'Translate', source, self.root,
             'r1', 'fixture.Catalog', 'getFID'],
            capture_output=True, timeout=30,
        )
        self.assertEqual((legacy.returncode, legacy.stdout), (2, b''))
        self.assertIn(b'JD2J_REJECT unsupported', legacy.stderr)
        with self.assertRaisesRegex(Rejected, 'unreviewed_pattern'):
            compile_case('if (id == null) ' + fallback, patterns[:1])
        with self.assertRaisesRegex(Rejected, 'unreviewed_pattern'):
            compile_case(early, patterns, fields)
        with self.assertRaisesRegex(Rejected, 'unsupported_syntax'):
            compile_case('', patterns[:1], result_expr='"ignored"')
        other = 'new Regex(link.getPluginPatternMatcher(), OTHER).getMatch(0)'
        for body in (
            'if (id == null) { link.setUrlDownload("https://fixture.invalid/changed"); return ' + other + '; }',
            'String backup = ' + other + '; if (id == null) return backup;',
            'if (id == null || true) return ' + other + ';',
        ):
            with self.subTest(body=body), self.assertRaisesRegex(Rejected, 'unsupported_syntax'):
                compile_case(body, compiled, fields)
        for body in ('if (link != null) return id;', 'if (id == null) id = null;'):
            with self.subTest(body=body), self.assertRaisesRegex(Rejected, 'unsupported_syntax'):
                compile_case(body, patterns[:1])
        # RE2 treats the braces as literals but the Java class cannot initialize.
        invalid = '/old/(a{b})/'
        with self.assertRaisesRegex(Rejected, 'semantic_mismatch at'):
            compile_case(early, [compiled[0], (invalid, 0)], fields.replace(patterns[1][0], invalid))
        with self.assertRaisesRegex(Rejected, 'semantic_mismatch at'):
            compile_case('if (id == null) ' + fallback.replace(patterns[1][0], invalid), [patterns[0], (invalid, 34)])
        for altered in (
            fields.replace('static final', 'static'),
            fields.replace('static final', 'final'),
            fields.replace('Pattern.CASE_INSENSITIVE', 'Pattern.DOTALL'),
            fields.replace('"/old/([0-9]+)/"', 'System.getProperty("example")'),
        ):
            with self.subTest(declarations=altered), self.assertRaises(Rejected):
                compile_case(early, compiled, altered)
        for body in (
            'if (id == null) { ' + fallback + ' id = "overwrite"; }',
            'if (id != null) { ' + fallback + ' }',
            'String other = id; if (other == null) { ' + fallback + ' }',
            'if (id == null) { ' + fallback + ' } else { return null; }',
        ):
            with self.subTest(body=body), self.assertRaises(Rejected):
                compile_case(body)

    def test_trimmed_capture(self):
        files = self.regex_fixture({
            'jd/plugins/CryptedLink.java': 'package jd.plugins; public record CryptedLink(String getCryptedUrl) {}',
            'jd/http/Browser.java': 'package jd.http; public class Browser {}',
            'jd/plugins/PluginForDecrypt.java': """
package jd.plugins;
import java.util.regex.Pattern;
public class PluginForDecrypt {
    protected Pattern getSupportedLinks() { return Pattern.compile("/note/([a-z]+)/"); }
}
""",
            'fixture/Notebook.java': """
package fixture;
import jd.plugins.*;
import org.appwork.utils.Regex;
public class Notebook extends PluginForDecrypt {
    String getFileTitle(CryptedLink source, jd.http.Browser unused) {
        String address = source.getCryptedUrl();
        return new Regex(address, getSupportedLinks()).getMatch(0).replace("sep", " ").trim();
    }
    public static void main(String[] args) {
        try {
            System.out.print("text=" + new Notebook().getFileTitle(new CryptedLink(args[0]), null));
        } catch (NullPointerException missing) {
            System.out.print("null-receiver");
        }
    }
}
""",
        })
        subprocess.run(['javac', '-proc:none', '-d', self.root, *files], check=True, timeout=30)
        source = files[-1].read_bytes()
        meta = dict(self.source, file='fixture/Notebook.java', sha256=sha256(source).hexdigest())
        url = 'https://fixture.invalid'
        query = ('/note/([a-z]+)/', 0)
        args = [*self.java, 'Translate', files[-1], self.root, 'r1', 'fixture.Notebook', 'getFileTitle']

        def translate():
            data = subprocess.check_output(args, timeout=30)
            return feature.translate(
                data, files[-1].read_bytes(), meta, [url], 'demo', 'getFileTitle', 'crawler', [query], query
            )[0]

        program = translate()
        raw, dsl, _ = generate(self.compiler, program)
        binaries = (('dsl', dsl), ('wasm', wasm(self.compiler, raw)))
        for path in ('sepblueSep', 'sepbluesepsepfoxsep', 'sep', 'abc', '4'):
            address = url + '/note/' + path + '/'
            java = subprocess.check_output([*self.java, 'fixture.Notebook', address], timeout=15).decode()
            for rt, doc in binaries:
                case = dict(url=address, args=[], page=None)
                message = cohort.packet(program, case, [])
                message[rt] = b64encode(doc).decode()
                ref = dict(
                    requests=[], scalar=dict(kind=java.partition('=')[0], value=java.partition('=')[2])
                )
                actual = cohort.observe(self.observer, message, 'getFileTitle', case, ref)
                self.assertEqual(actual['status'], 'equal', actual)
        self.assertFalse(cohort.valid_reference('getFID', ref))
        self.assertFalse(
            cohort.valid_reference(
                'getFileTitle', dict(requests=[], scalar=dict(kind='null-receiver', value='x'))
            )
        )
        invalid = source.replace(b'.replace("sep", " ")', b'')
        files[-1].write_bytes(invalid)
        meta['sha256'] = sha256(invalid).hexdigest()
        self.assertRaisesRegex(Rejected, 'semantic_mismatch at', translate)

        literal = source.replace(
            b'new Regex(address, getSupportedLinks())', b'new jd.parser.Regex(address, "/note/([a-z]+)/")'
        )
        files[-1].write_bytes(literal)
        meta['sha256'] = sha256(literal).hexdigest()
        tree = subprocess.check_output(args, timeout=30)
        self.assertRaisesRegex(
            Rejected,
            'semantic_mismatch at',
            feature.translate,
            tree,
            literal,
            meta,
            [url],
            'demo',
            'getFileTitle',
            'crawler',
            [(query[0], 34)],
            None,
        )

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
