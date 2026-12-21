from dataclasses import replace
import json
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

from compiler.crawler import Crawlers, Recipe
from compiler.lower import Rejected
from compiler.track import PINS, Snapshot, compare, index, require_pin, synchronize
from tools.m0.mirror import files, tree_digest


MAPPER = 'jd.plugins.decrypter.Mapper'
ORIGIN = 'https://files.example'
UUID = '11111111-2222-4333-8444-555555555555'


def mapper(name, version, parent=''):
    suffix = ' + jd.plugins.Parent.SUFFIX' if name == 'Mapper' else ''
    return f"""package jd.plugins.decrypter;
public final class {name} {parent} {{
    public static String normalize(String input) {{
        return input.replace("/old/", "/v{version}/"){suffix};
    }}
}}"""


def fixture(root, version, parent_version=None):
    root.mkdir()
    parent = parent_version or version
    suffix = 'x' if parent == 3 else ''
    rows = {
        'jd.plugins.Parent': f'package jd.plugins; public class Parent {{ public static final int V = {parent}; public static final String SUFFIX = "{suffix}"; }}',
        'jd.plugins.Middle': 'package jd.plugins; public class Middle extends Parent {}',
        MAPPER: mapper('Mapper', version, 'extends jd.plugins.Middle'),
        'jd.plugins.decrypter.Sibling': mapper('Sibling', 1, 'extends jd.plugins.Middle'),
        'jd.plugins.hoster.Pending': """package jd.plugins.hoster;
            import static jd.plugins.Parent.V;
            public class Pending { int n = V; }""",
        'jd.plugins.decrypter.Other': '// fixture ' + str(version) + '\n' + mapper('Other', 1),
        'jd.plugins.decrypter.Unchanged': mapper('Unchanged', 1),
    }
    name = 'Removed' if version == 1 else 'New'
    rows['jd.plugins.decrypter.' + name] = mapper(name, version)
    for owner, body in rows.items():
        path = root / 'src' / (owner.replace('.', '/') + '.java')
        path.parent.mkdir(exist_ok=True, parents=True)
        path.write_bytes((body + '\n').encode())
    return root


def snapshot(root, revision, source):
    copy = shutil.copytree(source, root / f'replica-{revision}')
    entries = files(source)
    pin = dict(
        url='svn://127.0.0.1/fixture',
        uuid=UUID,
        revision=revision,
        sha256=tree_digest(entries),
        files=len(entries),
    )
    return Snapshot(source, copy, pin)


def approved(root, tree, version, owner=MAPPER, parent_version=None, origin=ORIGIN):
    # Only this self-authored fixture is executed. The production collector never runs Java from a snapshot.
    classes = root / f'oracle-{version}-{owner}'
    source = fixture(classes, version, parent_version)
    if tree_digest(files(source)) != tree:
        raise ValueError('oracle tree does not match the snapshot')
    oracle = classes / 'Oracle.java'
    oracle.write_text(
        'public class Oracle { public static void main(String[] a) {'
        f'for (String u: a) System.out.println({owner}.normalize(u));' + '}}',
        encoding='utf-8',
    )
    subprocess.run(
        ['javac', '-proc:none', '-d', classes, '-sourcepath', source / 'src', oracle],
        timeout=30,
        check=True,
    )
    urls = [origin + '/old/a', origin + '/old/%E3%81%82/old/b']
    java = (
        subprocess.check_output(['java', '-cp', classes, 'Oracle', *urls], timeout=15).decode().splitlines()
    )
    cases = dict(zip(['plain', 'encoded'], zip(urls, java, strict=True), strict=True))
    return Recipe(
        tree,
        'fixture-mapper',
        origin,
        re.escape(origin) + '/old/.*',
        'LicenseRef-Project',
        'JD-2J contributors',
        'Self-authored CI fixture <local> & test\u2028use only. No third-party redistribution grant.',
        'ALLOW',
        True,
        cases,
    )


class Tracking(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(temp.cleanup)
        root = cls.root = Path(temp.name)
        cls.old, cls.new = [snapshot(root, i, fixture(root / str(i), i)) for i in (1, 2)]
        cls.store = root / 'mirror.git'
        cls.recipe = approved(root, cls.new.pin['sha256'], 2)
        cls.builder = Crawlers(root, {MAPPER: cls.recipe})

    def test_unmeasured_attempt(self):
        report = synchronize(self.old, self.new, self.store, lambda *_: dict(status='unmeasured'))
        self.assertEqual(report['outcomes'], {'unmeasured': 4})
        self.assertGreater(report['rebuild_ns']['unmeasured'], 0)

    def test_affected_and_held(self):
        report = synchronize(self.old, self.new, self.store, self.builder)
        self.assertEqual(report['added'], ['jd.plugins.decrypter.New'])
        self.assertEqual(report['deleted'], ['jd.plugins.decrypter.Removed'])
        self.assertEqual(report['retire'], report['deleted'])
        self.assertEqual(report['modified'], ['jd.plugins.Parent', MAPPER])
        self.assertEqual(report['changed_files'], 5)
        self.assertEqual(report['raw_only'], ['src/jd/plugins/decrypter/Other.java'])
        self.assertEqual(len(report['rights_review']), 5)
        self.assertIn('jd.plugins.Middle', report['affected'])
        self.assertEqual(
            set(report['results']),
            {
                MAPPER,
                'jd.plugins.decrypter.New',
                'jd.plugins.decrypter.Sibling',
                'jd.plugins.hoster.Pending',
            },
        )
        self.assertEqual(report['outcomes'], {'tested': 1, 'manual_review': 3})
        self.assertEqual(report['rebuild_ns'].keys(), report['outcomes'].keys())
        self.assertGreater(min(report['rebuild_ns'].values()), 0)
        self.assertLessEqual(sum(report['rebuild_ns'].values()), report['elapsed_ns'])
        for owner, result in report['results'].items():
            if owner == MAPPER:
                self.assertEqual(result['status'], 'tested')
                for runtime in ('dsl', 'wasm'):
                    variant = result['record']['variants'][runtime]
                    self.assertEqual(variant['status'], 'equal')
                    self.assertEqual(variant['cases'].keys(), self.recipe.cases.keys())
                self.assertEqual(
                    json.loads(result['payloads']['dsl'])['manifest']['version'],
                    '1.0.2',
                )
            else:
                self.assertEqual(result, dict(status='held', reason='manual_review'))
        self.assertEqual(len(report['mirrors']), 2)
        self.assertNotEqual(*[item['git'] for item in report['mirrors']])

    def test_review_and_differential_required(self):
        name = 'src/' + MAPPER.replace('.', '/') + '.java'
        for reason, recipe in [
            ('manual_review', replace(self.recipe, tree=self.old.pin['sha256'])),
            ('manual_review', replace(self.recipe, cases={})),
            ('manual_review', replace(self.recipe, redistribution='HOLD')),
            ('manual_review', replace(self.recipe, full_class=False)),
            ('manual_review', replace(self.recipe, license='NONE')),
            ('manual_review', replace(self.recipe, license='Unknown')),
            ('manual_review', replace(self.recipe, copyright='noassertion')),
            ('manual_review', replace(self.recipe, terms=' UNKNOWN ')),
            (
                'differential_failure',
                replace(self.recipe, cases={'x': (ORIGIN + '/old/a', ORIGIN + '/bad')}),
            ),
        ]:
            with self.subTest(reason=reason), self.assertRaisesRegex(Rejected, reason):
                self.builder.approvals = {MAPPER: recipe}
                try:
                    self.builder(MAPPER, name, self.new)
                finally:
                    self.builder.approvals = {MAPPER: self.recipe}

    def test_fixed_coordinates_and_snapshot(self):
        name = 'src/' + MAPPER.replace('.', '/') + '.java'
        trial = self.root / 'rerun'
        trial.mkdir()
        again = Crawlers(trial, {MAPPER: self.recipe})
        self.assertEqual(self.builder(MAPPER, name, self.new), again(MAPPER, name, self.new))
        altered = shutil.copytree(self.new.source, trial / 'changed')
        (altered / 'README').write_bytes(b'no longer approved')
        with self.assertRaisesRegex(Rejected, 'snapshot_changed'):
            again(MAPPER, name, replace(self.new, source=altered))

    def test_isolation_required(self):
        untrusted = replace(self.new, pin=dict(self.new.pin, url='svn://source.example/fixture'))
        with self.assertRaisesRegex(Rejected, 'offline_lab_required'):
            self.builder(MAPPER, 'src/jd/plugins/decrypter/Mapper.java', untrusted)

    def test_trust_coordinates(self):
        pinned = json.loads(PINS.read_bytes())['trunk']
        require_pin(pinned)
        future = {k: v for k, v in pinned.items() if k not in ('git', 'ref')}
        future['revision'] += 1
        require_pin(future)
        for bad in [
            dict(pinned, extra=True),
            dict(pinned, sha256='f' * 64),
            dict(future, url='file:///'),
            dict(future, uuid=UUID),
            dict(future, revision=True),
            dict(future, files=0),
            dict(future, revision=pinned['revision'] - 1),
            dict(future, sha256=None),
        ]:
            with self.assertRaises(Rejected):
                require_pin(bad)

    def test_parent_alone(self):
        base = fixture(self.root / 'shared1', 1)
        old = snapshot(self.root, 30, base)
        folder = fixture(self.root / 'shared2', 1, 2)
        new = snapshot(self.root, 31, folder)
        target = self.root / 'parent-rebuild'
        target.mkdir()
        builder = Crawlers(target, {MAPPER: approved(target, new.pin['sha256'], 1, parent_version=2)})
        report = synchronize(old, new, self.store, builder)
        self.assertEqual(report['results'][MAPPER]['status'], 'tested')
        self.assertEqual(report['modified'], ['jd.plugins.Parent'])
        self.assertEqual(
            list(report['rebuild']), [MAPPER, 'jd.plugins.decrypter.Sibling', 'jd.plugins.hoster.Pending']
        )

    def test_static_import_switch(self):
        def nested(revision, owner):
            root = self.root / f'nested-{revision}'
            folder = root / 'src/jd/plugins'
            (folder / 'decrypter').mkdir(parents=True)
            (folder / 'Outer.java').write_text(
                'package jd.plugins; public class Outer {'
                'public static class A { public static int get() { return 1; } }'
                'public static class B { public static int get() { return 2; } } }',
                encoding='utf-8',
            )
            (folder / 'decrypter/Child.java').write_text(
                f'package jd.plugins.decrypter; import static jd.plugins.Outer.{owner}.get;'
                'public class Child { int run(){return get();} }',
                encoding='utf-8',
            )
            return snapshot(root.parent, revision, root)

        report = compare(nested(20, 'A'), nested(21, 'B'), self.store)
        self.assertEqual(report['modified'], ['jd.plugins.decrypter.Child'])
        self.assertEqual(report['raw_only'], [])
        self.assertEqual(list(report['rebuild']), report['modified'])

    def test_retired_class_on_frozen_classpath(self):
        classes = self.root / 'tools'
        baseline = self.root / 'baseline'
        source = self.root / 'Retired.java'
        source.write_text('package jd.plugins; public class Retired {}', encoding='utf-8')
        for folder, path in [(classes, PINS.parents[2] / 'tools/m0/lab/Impact.java'), (baseline, source)]:
            folder.mkdir()
            subprocess.run(['javac', '-proc:none', '-d', folder, path], timeout=30, check=True)
        self.assertIn(MAPPER, index(self.new, classes, baseline))
        root = fixture(self.root / 'resurrected', 2)
        (root / 'src/jd/plugins/Child.java').write_text(
            'package jd.plugins; public class Child extends Retired {}', encoding='utf-8'
        )
        with self.assertRaisesRegex(Rejected, 'unresolved_dependency'):
            index(snapshot(self.root, 40, root), classes, baseline)

    def test_do_not_guess(self):
        with self.assertRaisesRegex(Rejected, 'unexpected_revision'):
            compare(self.new, self.old, self.store)
        with self.assertRaisesRegex(Rejected, 'unexpected_revision'):
            compare(
                self.old,
                replace(self.new, pin=dict(self.new.pin, uuid='other')),
                self.store,
            )
        with self.assertRaisesRegex(ValueError, 'unexpected snapshot'):
            compare(
                self.old,
                replace(self.new, pin=dict(self.new.pin, sha256='0' * 64)),
                self.store,
            )
        for i, (file, reason) in enumerate(
            [
                ('src/jd/plugins/Broken.java', 'unresolved_dependency'),
                ('build.xml', 'non_java_change'),
            ],
            3,
        ):
            source = fixture(self.root / str(i), i)
            (source / file).write_text('public class Broken extends Missing {}', encoding='utf-8')
            with self.assertRaisesRegex(Rejected, reason):
                compare(self.old, snapshot(self.root, i, source), self.store)
