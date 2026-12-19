import json
import os
import re
import tempfile
import unittest
from graphlib import TopologicalSorter
from hashlib import sha256
from pathlib import Path
from unittest.mock import patch

from tools.m0.acquire import acquire
from tools.m0.measurements import checked_trials, summarize
from tools.m0.mirror import files, tree_digest, versions
from tools.m0.report import impact, report
from tools.m0.rights import new_ledger
from tools.m0.run_lab import check_runtime, check_sources

DATA = Path('docs/verification/data')


class Evidence(unittest.TestCase):
    def test_runtime_rejects_replaced_local_manifest_and_payload(self):
        with tempfile.TemporaryDirectory() as tmp:
            cache = Path(tmp)
            build = cache / 'runtime'
            build.mkdir()
            entry = build / 'synthetic'
            entry.write_bytes(b'first')
            pin = tree_digest(files(build))
            manifest = cache / 'runtime-hashes.json'
            manifest.write_text(json.dumps(files(build)))
            self.assertEqual(check_runtime(cache, pin), build)
            entry.write_bytes(b'replacement')
            manifest.write_text(json.dumps(files(build)))
            with self.assertRaisesRegex(ValueError, 'approved runtime'):
                check_runtime(cache, pin)

    def test_private_ledger_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            cache = Path(tmp).resolve() / 'private'
            cache.mkdir(mode=0o700)
            target = cache / 'rights.jsonl'
            if os.name != 'posix':
                with self.assertRaises(ValueError):
                    new_ledger(cache, target)
                self.assertFalse(target.exists())
                return
            with new_ledger(cache, target) as output:
                self.assertEqual(os.fstat(output.fileno()).st_mode & 0o777, 0o600)
            with self.assertRaises(FileExistsError):
                new_ledger(cache, target)
            with self.assertRaises(ValueError):
                new_ledger(cache, cache.parent / 'outside')
            cache.chmod(0o755)
            with self.assertRaises(ValueError):
                new_ledger(cache, cache / 'unsafe')

    def test_mismatched_report_inputs(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            candidate = root / 'different.tsv'
            candidate.write_bytes(b'mismatch')
            with self.assertRaisesRegex(ValueError, 'different experiment input'):
                report(root, root, root, candidate, root / 'report')
            self.assertFalse((root / 'report').exists())

    def test_source_controls(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            with self.assertRaisesRegex(ValueError, 'unexpected source'):
                acquire(root / 'unknown', {'trunk': {'revision': 1, 'url': 'svn://example.invalid/other'}})
            sample = root / 'full/trunk'
            sample.mkdir(parents=True)
            (sample / 'file').write_bytes(b'sample')
            pins = {'trunk': {'sha256': tree_digest(files(sample))}}
            with patch('tools.m0.run_lab.ROOT', root):
                folder = root / 'upstream/manifests'
                folder.mkdir(parents=True)
                (folder / 'snapshots.json').write_text(json.dumps(pins))
                check_sources(root)
                (sample / 'file').write_bytes(b'changed')
                with self.assertRaisesRegex(ValueError, 'changed'):
                    check_sources(root)

    def test_version_provenance(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            listings = root / 'lists'
            listings.mkdir()
            pin = dict(url='svn://example.org/trunk', uuid='unique', revision=4, files=1)
            path = root / 'checkouts/trunk/file'
            (listings / 'trunk-wc.xml').write_text(
                f'<info><entry kind="file" revision="4" path="{path}">'
                f'<url>{pin["url"]}</url><repository><uuid>unique</uuid></repository>'
                '<commit revision="3"/></entry></info>'
            )
            (listings / 'trunk.xml').write_text(
                f'<lists><list path="{pin["url"]}"><entry kind="file">'
                '<name>file</name><commit revision="3"/></entry></list></lists>'
            )
            props = listings / 'trunk-local-externals.xml'
            props.write_text('<properties/>')
            self.assertEqual(versions(root, 'trunk', pin), {'file': 3})
            with self.assertRaisesRegex(ValueError, 'mixed'):
                versions(root, 'trunk', dict(pin, uuid='other'))
            props.write_text('<properties><property/></properties>')
            with self.assertRaisesRegex(ValueError, 'externals'):
                versions(root, 'trunk', pin)

    def test_benchmark_evidence(self):
        metrics = set('start_ms rss_MB pss_MB single_s parallel_s single_MiBs parallel_MiBs overlap_s'.split())
        for name in ('baseline.json', 'baseline-repeat.json'):
            data = json.loads((DATA / name).read_bytes())
            self.assertEqual(set(summarize(data)), {'cold', 'warm'})
            for trials in data.values():
                self.assertEqual(len(trials), 5)
                for row in trials:
                    self.assertEqual(set(row), metrics)
                    self.assertTrue(all(type(v) in (int, float) and v > 0 for v in row.values()))
                    self.assertAlmostEqual(row['single_s'] * row['single_MiBs'], 32)
                    self.assertAlmostEqual(row['parallel_s'] * row['parallel_MiBs'], 64)
        size = 32 * 1024**2
        events = [
            dict(method=verb, path=f'/sample-{count}-{i}.bin', bytes=size, start=2, end=4)
            for count in [1, 2]
            for i in range(count)
            for verb in ('HEAD', 'GET')
        ]
        rows = [
            dict(
                profile=profile,
                trial=trial,
                cache_entries=0 if profile == 'cold' else 3,
                hosts=3544,
                verified_files=3,
                events=events,
                overlap_ns=2,
                processes_kib={'test': {'Rss': 5, 'Pss': 4}},
                transfer_ns=[3, 4],
                startup_ns=2,
            )
            for trial in range(1, 6)
            for profile in ['cold', 'warm']
        ]
        self.assertEqual(len(checked_trials(dict(samples=rows, size=size))['warm']), 5)
        rows[0]['overlap_ns'] = 0
        with self.assertRaisesRegex(ValueError, 'parallel'):
            checked_trials(dict(samples=rows, size=size))

    def test_totals(self):
        plugins = json.loads((DATA / 'plugins.json').read_bytes())
        self.assertEqual(sum(plugins['levels'].values()), plugins['candidates'])
        self.assertEqual(plugins['graph_roles']['declaration'], plugins['nodes'])
        self.assertEqual(sum(plugins['graph_roles'].values()), sum(plugins['graph_kinds'].values()))
        registry = plugins['registration']
        self.assertEqual(sum(registry['by_kind'].values()), registry['total'])
        self.assertEqual(registry['classes'] + len(registry['absent']), plugins['candidates'])
        comparison = json.loads((DATA / 'comparison.json').read_bytes())
        self.assertEqual(comparison['hashes']['java.json'], comparison['hashes']['native.json'])
        self.assertEqual(len(comparison['equal']), 8)
        rights = json.loads((DATA / 'rights.json').read_bytes())
        self.assertEqual(sum(rights['projects'].values()), rights['counts']['files'])
        self.assertEqual(sum(rights['java_markers'].values()), rights['counts']['java'])
        scope = rights['local_scope']
        self.assertEqual(scope['other_files'] + scope['isolated_samples'], rights['counts']['files'])
        self.assertEqual(scope['pending_review'], rights['counts']['files'])
        self.assertLessEqual(scope['translation_samples'], scope['isolated_samples'])
        self.assertEqual(rights['redistribution'], 'HOLD')
        self.assertEqual(json.loads(Path('upstream/manifests/redistribution.json').read_bytes()), {})

    def test_plan_and_action_pins(self):
        plan = Path('docs/PROJECT_PLAN.md').read_bytes()
        self.assertEqual(
            sha256(plan).hexdigest(), '609b6cba37f501157f72057c7de9be0e0dd2cd1df6585e03605a5e626de7d977'
        )
        issues = re.findall(
            r'^## (M0-\d+ .+)$', Path('docs/milestones/M0-ISSUES.md').read_text(encoding='utf-8'), re.M
        )
        self.assertEqual(len(issues), 18)
        for title in issues:
            issue, _, text = title.partition(' ')
            self.assertIn(f'| {issue} | {text} |', plan.decode())
        workflow = Path('.github/workflows/m0.yml').read_text()
        uses = re.findall(r'uses:\s*(\S+)', workflow)
        self.assertEqual(len(uses), 4)
        self.assertTrue(all(re.fullmatch(r'actions/[\w-]+@[0-9a-f]{40}', a) for a in uses))
        self.assertIn('contents: read', workflow)
        self.assertNotIn('pull_request_target', workflow)
        self.assertNotIn('secrets.', workflow)

    def test_milestone_dependencies(self):
        roadmap = Path('docs/ROADMAP.md').read_text(encoding='utf-8')
        graph = {'M0-18': set()}
        for line in roadmap.splitlines():
            if not line.startswith('| M'):
                continue
            issue, priority, owner, needs, acceptance, metric = map(str.strip, line.strip('|').split('|'))
            self.assertNotIn(issue, graph)
            self.assertRegex(issue, r'^M(?:[1-9]|10)-\d{2}$')
            self.assertIn(priority, ('P0', 'P1', 'P2'))
            self.assertTrue(owner and acceptance and metric)
            graph[issue] = set(needs.split(', '))
        self.assertEqual({k.split('-')[0] for k in graph}, {f'M{i}' for i in range(11)})
        order = list(TopologicalSorter(graph).static_order())
        self.assertEqual(set(order), set(graph))
        self.assertEqual(order[:2], ['M0-18', 'M1-01'])
        self.assertEqual(impact(graph, order[-1]), set(graph) - {order[-1]})

    def test_local_document_links(self):
        for path in [*Path('.').glob('*.md'), *Path('docs').rglob('*.md')]:
            for target in re.findall(r'\]\(([^)\s#]+)', path.read_text(encoding='utf-8')):
                if '://' not in target:
                    self.assertTrue((path.parent / target).exists(), f'{path} -> {target}')
