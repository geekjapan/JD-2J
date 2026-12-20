from copy import deepcopy
from hashlib import sha256
from pathlib import Path
import subprocess
import tempfile
import unittest

from compiler import entries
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
        (dest / 'PluginForDecrypt.java').write_text('package jd.plugins; public class PluginForDecrypt {}')
        (dest / 'Account.java').write_text('package jd.plugins; public class Account {}')
        (dest / 'DownloadLink.java').write_text(
            'package jd.plugins; public class DownloadLink {public enum AvailableStatus { TRUE }}'
        )
        (dest / 'PluginForHost.java').write_text("""
package jd.plugins;
public abstract class PluginForHost {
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
        self.assertEqual(len(self.index[self.owner]['declarations']), 2)
        self.assertEqual([m['status'] for m in self.points], ['awaiting_review', 'parent', 'framework'])
        self.assertEqual(self.points[1]['owner'], 'jd.plugins.hoster.Parent')
        self.assertEqual(self.points[1]['position'], '5:5')
        self.assertEqual(self.points[0]['position'], '8:5')
        self.records[self.owner]['parents'].pop()
        self.assertRaises(Rejected, entries.resolve, self.records, self.classes)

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
        prior = {(self.owner, self.method['entry']): self.method}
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
        result = subprocess.run(
            [
                'java',
                '-Djd2j.typed=true',
                '-Djd2j.features=true',
                '-cp',
                self.folder,
                'Translate',
                source,
                self.src,
                'r54386',
                self.owner,
                item['entry'],
            ],
            capture_output=True,
            check=True,
            timeout=30,
        )
        with tempfile.TemporaryDirectory() as temp:
            out = Path(temp)
            features = entries.cohort.features
            features.save_translation(result, out)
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

    def test_invalid_declarations(self):
        missing = deepcopy(self.classes)
        del missing['jd.plugins.PluginForHost']['methods'][entries.SLOTS['HostPlugin'][0]]
        self.assertRaises(Rejected, entries.resolve, self.records, missing)
        with tempfile.TemporaryDirectory() as temp:
            target = Path(temp)
            for name in ('classes.tsv', 'methods.tsv', 'errors.tsv'):
                (target / name).write_bytes((self.folder / name).read_bytes())
            with (target / 'methods.tsv').open('ab') as out:
                out.write((self.folder / 'methods.tsv').read_bytes().splitlines(keepends=True)[-1])
            self.assertRaisesRegex(Rejected, 'invalid_declaration', entries.declarations, target)
            with (target / 'errors.tsv').open('a') as out:
                out.write('sample.java\t3\tmissing\n')
            self.assertRaisesRegex(Rejected, 'incomplete_analysis', entries.declarations, target)
