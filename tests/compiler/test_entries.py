from copy import deepcopy
from hashlib import sha256
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from compiler import classes, entries
from compiler.driver import ROOT
from compiler.lower import Rejected


class Entries(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(temp.cleanup)
        cls.folder = Path(temp.name)
        cls.src = cls.folder / 'full/trunk/src'
        dest = cls.src / 'jd/plugins'
        (dest / 'decrypter').mkdir(parents=True)
        (dest / 'hoster').mkdir()
        (dest / 'Plugin.java').write_text(
            'package jd.plugins; public class Plugin { public int common(){return 4;} }'
        )
        (dest / 'CryptedLink.java').write_text('package jd.plugins; public class CryptedLink {}')
        control = cls.src / 'jd/controlling'
        (control / 'linkcrawler').mkdir(parents=True)
        (control / 'ProgressController.java').write_text(
            'package jd.controlling; public class ProgressController {}'
        )
        (control / 'linkcrawler/CrawledLink.java').write_text(
            'package jd.controlling.linkcrawler; public class CrawledLink {}'
        )
        (dest / 'PluginForDecrypt.java').write_text("""
package jd.plugins;
public abstract class PluginForDecrypt extends Plugin {
    public abstract java.util.ArrayList<String> decryptIt(CryptedLink a, jd.controlling.ProgressController b);
    public java.util.ArrayList<String> decryptIt(jd.controlling.linkcrawler.CrawledLink c) { return null; }
}
""")
        (dest / 'External.java').write_text(
            'package jd.plugins; public interface External { default int other() {return 5;} }'
        )
        cls.crawler = 'jd.plugins.decrypter.Both'
        cls.crawler_source = dest / 'decrypter/Both.java'
        cls.crawler_source.write_text("""
package jd.plugins.decrypter;
class Narrow extends java.util.ArrayList<String> { private static final long serialVersionUID = 1L; }
public class Both extends jd.plugins.PluginForDecrypt implements Defaulted, jd.plugins.External {
    public java.util.ArrayList<String> decryptIt(jd.plugins.CryptedLink a, jd.controlling.ProgressController b) {
        boolean matched = "abc".matches("ab.*");
        return null;
    }
    public Narrow decryptIt(jd.controlling.linkcrawler.CrawledLink c) {
        while (true) {}
    }
}
interface Defaulted { default int declared() { return 3; } }
""")
        (cls.folder / 'owners.txt').write_bytes((cls.crawler + '\njd.plugins.hoster.Own\n').encode())
        (dest / 'Account.java').write_text('package jd.plugins; public class Account {}')
        (dest / 'DownloadLink.java').write_text(
            'package jd.plugins; public class DownloadLink {public enum AvailableStatus { TRUE }}'
        )
        (cls.src / 'jd/http').mkdir()
        (cls.src / 'jd/http/Browser.java').write_text('package jd.http; public class Browser {}')
        (dest / 'PluginForHost.java').write_text("""
package jd.plugins;
public abstract class PluginForHost extends Plugin {
    public void correctDownloadLink(DownloadLink link) {}
    public jd.http.Browser createNewBrowserInstance() { return null; }
    public abstract DownloadLink.AvailableStatus requestFileInformation(DownloadLink link);
    public abstract void handleFree(DownloadLink link);
    public void handlePremium(DownloadLink link, Account account) {}
}
""")
        source = dest / 'hoster/Own.java'
        source.write_text("""
package jd.plugins.hoster;
import jd.plugins.*;
abstract class Parent extends PluginForHost {
    public void handleFree(DownloadLink link) {}
}
public class Own extends Parent {
    public DownloadLink.AvailableStatus requestFileInformation(DownloadLink link) {
        return DownloadLink.AvailableStatus.TRUE;
    }
    public void requestFileInformation(String other) { while (true) {} }
    public void handleFree(String other) {}
    private void handleFree(int hidden) {}
    public static void ignore() {}
}
""")
        subprocess.run(
            [
                'javac',
                '-Xlint:all',
                '-Werror',
                '-proc:none',
                '-encoding',
                'UTF-8',
                '-d',
                cls.folder,
                ROOT / 'tools/m0/lab/Analyze.java',
                ROOT / 'tools/m0/lab/Translate.java',
            ],
            check=True,
            timeout=60,
        )
        subprocess.run(
            [
                'java',
                '-cp',
                cls.folder,
                'Analyze',
                cls.src,
                cls.folder,
                cls.src,
                'entries',
            ],
            check=True,
            timeout=60,
        )
        cls.classes = entries.declarations(cls.folder)
        cls.owner = 'jd.plugins.hoster.Own'
        cls.digest = sha256(source.read_bytes()).hexdigest()

    def setUp(self):
        self.records = {
            self.owner: dict(
                kind='HostPlugin',
                level='L1',
                parents=['jd.plugins.hoster.Parent', 'jd.plugins.PluginForHost'],
                rights=dict(decision='needs-method-review'),
                source=dict(sha256=self.digest),
            )
        }
        self.index = entries.resolve(self.records, self.classes)
        self.points = self.index[self.owner]['entries']
        self.proof = dict(
            sha256=self.digest,
            revision=54386,
            review=dict(translation='HOLD'),
            redistribution='HOLD',
            markers=['GPL-3.0-or-later'],
            claims=['fixture'],
            copyright_lines=[1],
        )
        self.rights = {'src/jd/plugins/hoster/Own.java': self.proof}
        self.method = dict(
            owner=self.owner,
            entry='requestFileInformation',
            signature=self.points[0]['signature'],
            position=self.points[0]['position'],
            approval='local-only',
            sha256=self.digest,
            cases=[],
        )
        self.plan = dict(
            schema='entries/1',
            purpose='translation-only',
            redistribution='HOLD',
            revision=54386,
            entries=[self.method],
        )

    def test_declared_and_inherited(self):
        self.assertEqual(len(self.index[self.owner]['declarations']), 3)
        self.assertEqual([m['status'] for m in self.points], ['awaiting_review', 'parent', 'framework'])
        self.assertEqual(self.points[1]['owner'], 'jd.plugins.hoster.Parent')
        self.assertEqual(self.points[1]['position'], '5:5')
        self.assertEqual(self.points[0]['position'], '8:5')
        self.records[self.owner]['parents'].pop()
        self.assertRaises(Rejected, entries.resolve, self.records, self.classes)

    def test_class_inventory(self):
        self.records[self.owner]['level'] = 'L4'
        self.assertEqual(entries.resolve(self.records, self.classes), {})
        self.records[self.owner].update(api_surface=[], parent_calls=[], unresolved={})
        surface = classes.surface(self.records, self.classes)
        details = {self.owner: dict(kind='HostPlugin', rights='needs-method-review', inputs=2, methods=['example'],
                                    entry_generated=0, entry_refused=1)}
        review = dict(revision='r1')
        groups = {'synthetic': {'cases': ['match', 'fail']}}
        mapped = dict(entries=self.index)
        self.points[0].update(status='refused', reason='unsupported_api', failure_at='9:10')

        def pin():
            return classes.digest([review, surface, mapped, details, groups])

        def audit(proof):
            result = deepcopy(details)
            summary = classes.inventory(self.records, self.classes, result, mapped, groups, review, proof)
            self.assertEqual(summary['matched'], 0)
            self.assertEqual(summary['kinds']['HostPlugin']['java_unmeasured'], 1)
            return result[self.owner]['class_audit']

        proof = pin()
        for target, field, value in ((review, 'revision', 'r2'), (details[self.owner], 'inputs', 3),
                                     (groups['synthetic'], 'cases', ['match']), (self.points[0], 'position', '1:2')):
            with patch.dict(target, {field: value}), self.assertRaisesRegex(Rejected, 'changed_class_inventory'):
                audit(proof)
        with patch.dict(self.points[0], owner='unreviewed'), self.assertRaisesRegex(Rejected, 'mixed_declaration'):
            audit(pin())
        result = audit(proof)
        self.assertEqual(result['status'], 'unsupported')
        self.assertEqual(result['slots'][0]['reason'], 'unsupported_api')
        self.assertEqual(len(result['preparation']), 2)
        self.assertIn('runtime-dependencies', result['missing'])
        self.points[0]['reason'] = 'unreviewed_pattern'
        self.assertEqual(audit(pin())['status'], 'review-needed')

    def test_entry_approval(self):
        def allowed(selection):
            return entries.approved(self.index, selection, self.rights, {})

        self.assertEqual(len(allowed(self.plan)), 1)
        self.assertRaises(Rejected, allowed, dict(self.plan, entries=[self.method, self.method]))
        for change in (
            dict(position='1:1'),
            dict(sha256='a'),
            dict(owner='missing'),
            dict(entry='handleFree'),
            dict(cases=[{}]),
            dict(signature='()void'),
            dict(approval='publish'),
        ):
            with self.subTest(change=change):
                self.assertRaises(Rejected, allowed, dict(self.plan, entries=[dict(self.method, **change)]))
        self.proof['claims'] = []
        self.assertRaises(Rejected, allowed, self.plan)
        self.proof['claims'] = ['fixture']
        self.records[self.owner]['rights']['decision'] = 'rights-hold'
        self.index = entries.resolve(self.records, self.classes)
        self.assertRaises(Rejected, allowed, self.plan)
        self.assertEqual(entries.summarize(self.index, {}, {})['slots'], {'rights_hold': 3})

    def test_partial_is_not_class_compatibility(self):
        self.points[0].update(status='generated', hashes=dict(ir='a'))
        prior = {(self.owner, self.method['entry'], self.method['signature']): self.method}
        original = {self.owner: dict(hashes=dict(ir='a'))}
        report = entries.summarize(self.index, prior, original)
        self.assertEqual(report['tested_features'], 1)
        self.assertEqual(report['full_class_verified'], 0)
        self.assertEqual(report['reasons'], {'parent': 1})
        self.assertRaises(Rejected, entries.summarize, self.index, prior, {})
        self.assertRaises(Rejected, entries.summarize, self.index, prior, {self.owner: dict(hashes={})})
        self.points[0].update(status='refused', reason='unsupported_api', failure_at='9:9')
        self.assertEqual(entries.summarize(self.index, {}, {})['refusals'], {'unsupported_api': 1})
        self.assertRaises(Rejected, entries.summarize, self.index, prior, original)
        self.points[0].pop('failure_at')
        self.assertRaisesRegex(Rejected, 'invalid_refusal', entries.summarize, self.index, {}, {})

    def test_entry_compilation(self):
        point, item = entries.approved(self.index, self.plan, self.rights, {})[0]
        source = self.src / 'jd/plugins/hoster/Own.java'
        result = self.translate(item, source)
        self.assertEqual(result.returncode, 0)
        self.check_translation(point, item, result)

    def translate(self, item, source):
        return subprocess.run(
            [
                'java',
                '-Djd2j.typed=true',
                '-Djd2j.entry=' + entries.cohort.features.selection(item),
                '-Djd2j.features=true',
                '-cp',
                self.folder,
                'Translate',
                source,
                self.src,
                'r54386',
                item['owner'],
                item['entry'],
            ],
            capture_output=True,
            timeout=30,
        )

    def check_translation(self, point, item, result):
        with tempfile.TemporaryDirectory() as temp:
            out = Path(temp)
            features = entries.cohort.features
            features.save_translation(result, out, item)
            binding = out / 'entry.sha256'
            binding.write_text(features.entry_receipt(item, out), encoding='ascii')
            self.assertRaisesRegex(
                Rejected,
                'declaration_mismatch',
                entries.compile_entry,
                point,
                dict(item, position='1:1'),
                self.folder,
                out,
                (),
            )
            entries.compile_entry(point, item, self.folder, out, entries.driver.build(out))
            self.assertEqual(point['status'], 'generated')
            for name in ('ir', 'dsl', 'wasm'):
                self.assertEqual(
                    sha256((out / ('module.' + name)).read_bytes()).hexdigest(), point['hashes'][name]
                )
            self.assertEqual(entries.summarize(self.index, {}, {})['tested_features'], 0)
            (out / 'method.typed').unlink()
            (out / 'rejected').write_bytes(b'JD2J_REJECT unsupported API at 9:12')
            self.assertRaisesRegex(
                Rejected, 'changed_translation', entries.compile_entry, point, item, self.folder, out, ()
            )
            binding.write_text(features.entry_receipt(item, out), encoding='ascii')
            entries.compile_entry(point, item, self.folder, out, ())
            self.assertEqual((point['reason'], point['failure_at']), ('unsupported_api', '9:12'))
            (out / 'rejected').write_bytes(b'JD2J_REJECT unsupported API at 9:13')
            self.assertRaisesRegex(
                Rejected, 'changed_translation', entries.compile_entry, point, item, self.folder, out, ()
            )

    def test_crawler_overloads(self):
        digest = sha256(self.crawler_source.read_bytes()).hexdigest()
        owner = self.crawler
        records = {
            owner: dict(
                self.records[self.owner],
                kind='DecrypterPlugin',
                parents=['jd.plugins.PluginForDecrypt'],
                source=dict(sha256=digest),
            )
        }
        index = entries.resolve(records, self.classes)
        first, second = index[owner]['entries']
        others = {m['entry']: m for m in index[owner]['other_methods']}
        self.assertEqual(
            {name: m['status'] for name, m in others.items()},
            {'common': 'not_selected', 'declared': 'interface', 'other': 'interface_not_indexed'},
        )
        self.assertIsNone(others['other']['position'])
        self.assertEqual(others['declared']['owner'], 'jd.plugins.decrypter.Defaulted')
        self.assertTrue(others['declared']['position'])
        self.assertEqual([m['owner'] for m in (first, second)], [owner, owner])
        self.assertTrue(second['signature'].endswith('jd.plugins.decrypter.Narrow'))
        self.assertTrue(second['contract'].endswith('java.util.ArrayList'))
        previous = {(owner, 'decryptIt', first['signature']): dict(origins=['https://reviewed.invalid'])}
        rights = {'src/jd/plugins/decrypter/Both.java': dict(self.proof, sha256=digest)}
        review = [
            dict(
                self.method,
                owner=owner,
                entry='decryptIt',
                sha256=digest,
                signature=m['signature'],
                position=m['position'],
            )
            for m in (first, second)
        ]
        self.assertEqual(
            len(entries.approved(index, dict(self.plan, entries=review[:1]), rights, previous)), 1
        )
        both = entries.approved(index, dict(self.plan, entries=review), rights, previous)
        self.assertNotEqual(both[0][1]['origins'], both[1][1]['origins'])
        features = entries.cohort.features
        for i, (point, item) in enumerate(both):
            with tempfile.TemporaryDirectory() as tmp:
                folder = Path(tmp)
                result = self.translate(item, self.crawler_source)
                self.assertEqual(result.returncode, 2 if i else 0)
                self.assertRaisesRegex(
                    ValueError,
                    'declaration mismatch',
                    features.save_translation,
                    result,
                    folder,
                    both[1 - i][1],
                )
                features.save_translation(result, folder, item)
                (folder / 'entry.sha256').write_text(features.entry_receipt(item, folder), encoding='ascii')
                entries.compile_entry(point, item, self.folder, folder, ())
                self.assertEqual(point['reason'], ['unreviewed_pattern', 'unsupported_syntax'][i])
                self.assertTrue(point['failure_at'].startswith(['6:', '10:'][i]))
        self.assertNotEqual(
            self.translate(dict(review[0], position=review[1]['position']), self.crawler_source).returncode, 0
        )
        first.update(status='generated', hashes={'ir': 'ok'})
        self.assertEqual(
            entries.summarize(index, previous, {owner: dict(hashes={'ir': 'ok'})})['tested_features'], 1
        )

    def test_invalid_declarations(self):
        partial = deepcopy(self.classes)
        del partial[self.owner]['members'][(self.owner, self.method['entry'], self.method['signature'])]
        self.assertRaisesRegex(Rejected, 'incomplete_declarations', entries.resolve, self.records, partial)
        missing = deepcopy(self.classes)
        del missing['jd.plugins.PluginForHost']['methods'][entries.SLOTS['HostPlugin'][0]]
        self.assertRaises(Rejected, entries.resolve, self.records, missing)
        with tempfile.TemporaryDirectory() as temp:
            target = Path(temp)
            for name in ('classes.tsv', 'methods.tsv', 'errors.tsv', 'members.tsv'):
                (target / name).write_bytes((self.folder / name).read_bytes())
            with (target / 'methods.tsv').open('ab') as out:
                out.write((self.folder / 'methods.tsv').read_bytes().splitlines(keepends=True)[-1])
            self.assertRaisesRegex(Rejected, 'invalid_declaration', entries.declarations, target)
            with (target / 'errors.tsv').open('a') as out:
                out.write('sample.java\t3\tmissing\n')
            self.assertRaisesRegex(Rejected, 'incomplete_analysis', entries.declarations, target)
