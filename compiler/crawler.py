"""Rebuild one explicitly reviewed Java URL mapper and replay both distributable targets."""

from base64 import b64encode
from dataclasses import dataclass
from hashlib import sha256
import json
from pathlib import Path
import subprocess
import uuid

from compiler.batch import assessment
from compiler.driver import ROOT, build, diagnose, generate, invoke, wasm
from compiler.lower import Rejected, translate
from tools.m0.release_gate import known_license
from tools.m0.run_lab import launch


@dataclass(frozen=True)
class Recipe:
    tree: str
    plugin: str
    origin: str
    pattern: str
    license: str
    copyright: str
    terms: str
    redistribution: str
    full_class: bool
    # Independently obtained Java results for the entire approved mapper contract.
    cases: dict[str, tuple[str, str]]


def replay(inspector, runtime, content, cases):
    manifest = json.loads(invoke(inspector, content, '-check-' + runtime))
    states = {}
    for name, (url, expected) in cases.items():
        request = dict(api='1.0', method='crawl_links', url=url)
        payload = {
            runtime: b64encode(content).decode(),
            'request': request,
            'replay': dict(clock_ms=946684800000, steps=[]),
        }
        result = json.loads(invoke(inspector, payload, '-native-replay'))
        if result != dict(
            result=dict(api='1.0', links=[expected]),
            requests=[],
            cookie=False,
            follow=False,
            exclusive=False,
            available=False,
        ):
            raise Rejected('differential_failure')
        states[name] = dict(status='equal', differences=[])
    artifact = dict(
        version=manifest['version'],
        api=manifest['api'],
        manifest=manifest,
        hashes={runtime: sha256(content).hexdigest()},
    )
    return assessment(artifact, None, states)


class Crawlers:
    def __init__(self, directory: Path, approvals: dict[str, Recipe], *, lab=None):
        self.lab = lab
        self.approvals = approvals
        self.directory = directory
        self.compiler, self.inspector = build(directory)
        if lab is not None:
            return
        subprocess.run(
            [
                'javac',
                '-proc:none',
                '-encoding',
                'UTF-8',
                '-d',
                directory,
                ROOT / 'tools/m0/lab/Translate.java',
            ],
            check=True,
            timeout=60,
        )

    def __call__(self, owner, name, snapshot):
        recipe = self.approvals.get(owner)
        pin = snapshot.pin
        if (
            not recipe
            or recipe.tree != pin['sha256']
            or recipe.redistribution != 'ALLOW'
            or recipe.full_class is not True
            or not recipe.cases
            or not all(recipe.cases)
            or not all(known_license(field) for field in (recipe.license, recipe.copyright, recipe.terms))
            or len(recipe.terms.encode()) > 65536
        ):
            raise Rejected('manual_review')
        inventory = snapshot.checked_files()
        if name not in inventory or name != 'src/' + owner.replace('.', '/') + '.java':
            raise Rejected('source_mismatch')
        path = snapshot.source / name
        data = path.read_bytes()
        if sha256(data).hexdigest() != inventory[name]:
            raise Rejected('snapshot_changed')
        revision = pin['revision']
        source = dict(
            repository=pin['url'],
            revision=f'r{revision}',
            file=name,
            sha256=sha256(data).hexdigest(),
            license=recipe.license,
            copyright=recipe.copyright,
        )
        typed = self.typed(snapshot, path, owner, revision)
        program, _ = translate(
            typed,
            data,
            source,
            [recipe.origin],
            recipe.pattern,
            recipe.plugin,
            single_link=True,
        )
        program['manifest']['version'] = f'1.0.{revision}'
        ir, dsl, _ = generate(self.compiler, program)
        payloads = dict(dsl=dsl, wasm=wasm(self.compiler, ir))
        row = dict(
            source=dict(sha256=source['sha256'], revision=revision, tree=recipe.tree),
            scope=dict(feature='crawl_links', cases=sorted(recipe.cases)),
            license_text=recipe.terms,
            probe=list(recipe.cases[min(recipe.cases)]),
            variants={
                kind: replay(self.inspector, kind, data, recipe.cases) for kind, data in payloads.items()
            },
            redistribution=recipe.redistribution,
            full_class='verified',
            gaps=[],
        )
        snapshot.checked_files()
        return dict(status='tested', plugin=recipe.plugin, record=row, payloads=payloads)

    def typed(self, snapshot, path, owner, revision):
        if self.lab is not None:
            out = self.lab / ('crawler-' + uuid.uuid4().hex)
            launch(
                self.lab,
                'crawler',
                out,
                candidate=(snapshot.source, snapshot.pin['sha256']),
                mapper=(owner, revision),
            )
            failure = out / 'translation-error'
            if failure.exists():
                raise diagnose(failure.read_bytes())
            return (out / 'mapper.typed').read_bytes()
        if not snapshot.fixture:
            raise Rejected('offline_lab_required')
        result = subprocess.run(
            [
                'java',
                '-Xmx512m',
                '-Djd2j.typed=true',
                '-Djd2j.sources=' + str(snapshot.source / 'src'),
                '-cp',
                self.directory,
                'Translate',
                path,
                self.directory / 'empty-classpath',
                f'r{revision}',
                owner,
                'normalize',
            ],
            capture_output=True,
            timeout=60,
        )
        if result.returncode:
            raise diagnose(result.stderr)
        return result.stdout
