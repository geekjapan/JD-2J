"""Build a portable archive outside the checkout. Nothing here signs, tags or uploads it."""

import argparse
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from zipfile import ZipFile, ZipInfo

from tools.m0.release_gate import verify

ROOT = Path(__file__).resolve().parents[1]
PROJECT = 'github.com/geekjapan/JD-2J'
PLATFORM = {'darwin': 'darwin', 'linux': 'linux', 'win32': 'windows'}[sys.platform]
EXE = '.exe' if os.name == 'nt' else ''
PROGRAMS = {
    'cli': 'cmd/jd2j',
    'daemon': 'cmd/daemon',
    'desktop': 'frontend/desktop',
    'native': 'frontend/native',
    'pluginctl': 'cmd/pluginctl',
}
DESKTOP_TAGS = 'production,release'
BASE = ['go', 'build', '-trimpath', '-mod=readonly', '-buildvcs=true']
CANDIDATE = 'v0.1.0-beta.1'
MACOS_TARGET = '12.0'
NOTICE = (
    f'JD-2J {CANDIDATE}. Internal verification only. No redistribution approval.\n'
    'See sbom.json for linked Go modules. System components are provided by the OS.\n'
    'The native window uses Cocoa on macOS, Win32 on Windows, or GTK 3 on Linux.\n'
    'The desktop requires WebView2 on Windows, WebKit on macOS, or GTK 3 and WebKitGTK 4.1 on Linux.\n'
)


def cgo(program, target):
    return '1' if program == 'native' or program == 'desktop' and target != 'windows' else '0'


def gui_environment():
    env = dict(os.environ, CGO_ENABLED='0' if EXE else '1', GOWORK='off')
    if PLATFORM == 'darwin':
        flags = f'-O2 -g -mmacosx-version-min={MACOS_TARGET}'
        env.update(CGO_CFLAGS=flags, CGO_LDFLAGS=flags)
    return env


def verify_macos_target(exe):
    report = subprocess.check_output(['xcrun', 'vtool', '-show-build', exe], text=True, timeout=30)
    fields = re.findall(r'^\s*(cmd|platform|minos)\s+(\S+)\s*$', report, re.MULTILINE)
    if fields != [('cmd', 'LC_BUILD_VERSION'), ('platform', 'MACOS'), ('minos', MACOS_TARGET)]:
        raise ValueError('unexpected macOS deployment target')


def verify_modules():
    for project in (ROOT, ROOT / PROGRAMS['desktop']):
        for action in ('download', 'verify'):
            subprocess.run(
                ['go', 'mod', action],
                cwd=project,
                env=dict(os.environ, GOWORK='off'),
                check=True,
                timeout=600,
            )


def build(folder):
    verify_modules()
    binaries = {}
    for key, path in PROGRAMS.items():
        target = folder / (Path(path).name + EXE)
        desktop = key == 'desktop'
        extra = (
            [
                '-tags',
                DESKTOP_TAGS + (',gtk3' if PLATFORM == 'linux' else ''),
                '-ldflags',
                '-s -w' + (' -H windowsgui' if os.name == 'nt' else ''),
            ]
            if desktop
            else []
        )
        if key == 'native':
            extra = ['-ldflags', '-s -w' + (' -H windowsgui' if EXE else '')]
        env = gui_environment() if desktop or key == 'native' else os.environ.copy()
        env.update(CGO_ENABLED=cgo(key, PLATFORM), GOWORK='off')
        subprocess.run(
            [*BASE, *extra, '-o', target, '.' if desktop else './' + path],
            cwd=ROOT / path if desktop else ROOT,
            env=env,
            check=True,
            timeout=600,
        )
        binaries[key] = target
    return binaries


def encoded(obj):
    return json.dumps(obj, sort_keys=True, separators=(',', ':'), ensure_ascii=False).encode() + b'\n'


def candidate_dependencies(compiler, modules, target):
    catalogue = json.loads((ROOT / 'tools/candidate-dependencies.json').read_bytes())
    selected = {(name, row['version']): row for name, row in catalogue.items() if target in row['targets']}
    if compiler != 'go1.26.12' or not selected or selected.keys() != modules.keys():
        raise ValueError('candidate dependency review required')
    pins = set()
    for sums in (ROOT / 'go.sum', ROOT / 'frontend/desktop/go.sum'):
        pins.update(sums.read_text(encoding='utf-8').splitlines())
    cache = Path(subprocess.check_output(['go', 'env', 'GOMODCACHE'], text=True, timeout=15).strip())
    for (name, version), row in selected.items():
        if f'{name} {version} {modules[name, version]}' not in pins:
            raise ValueError('unreviewed checksum')
        folder = cache / f'{name}@{version}'
        files = {
            f.name: sha256(f.read_bytes()).hexdigest()
            for f in folder.iterdir()
            if f.name.startswith(('LICENSE', 'NOTICE', 'PATENTS', 'AUTHORS', 'COPYING', 'COPYRIGHT'))
        }
        if 'LICENSE' not in files or files != row['files']:
            raise ValueError('unreviewed dependency notice')
    return selected


def records(head, hashes, compiler, modules, target, arch, candidate):
    if not re.fullmatch(r'go[0-9]+\.[0-9]+\.[0-9]+', compiler) or not modules:
        raise ValueError('unidentified build dependencies')
    if not all(
        name and version and re.fullmatch(r'h1:[a-zA-Z0-9/+]{43}=', checksum)
        for (name, version), checksum in modules.items()
    ):
        raise ValueError('missing Go checksum')
    files, subjects, components, settings = {}, [], [], {}
    for name, digest in sorted(hashes.items()):
        program = name.removesuffix('.exe')
        flags = dict(GOOS=target, GOARCH=arch, CGO_ENABLED=cgo(program, target))
        flags['-trimpath'] = 'true'
        if program == 'desktop':
            flags['-tags'] = DESKTOP_TAGS + (',gtk3' if target == 'linux' else '')
        if program in ('native', 'desktop') and candidate and target == 'darwin':
            flags['macosDeploymentTarget'] = MACOS_TARGET
        settings[name] = flags
        subjects.append(dict(name=name, digest=dict(sha256=digest)))
        components.append(
            dict(type='application', name=name, version=head, hashes=[dict(alg='SHA-256', content=digest)])
        )
    components.append(dict(type='framework', name='Go', version=compiler))
    reviewed = candidate_dependencies(compiler, modules, target) if candidate else {}
    for (mod, version), checksum in sorted(modules.items()):
        properties = [dict(name='go:h1', value=checksum)]
        if candidate:
            row = reviewed[mod, version]
            properties.append(dict(name='jd2j:primary-license', value=row['primary']))
            properties.append(
                dict(name='jd2j:notice-inventory-sha256', value=sha256(encoded(row['files'])).hexdigest())
            )
        components.append(dict(type='library', name=mod, version=version, properties=properties))
    bom = dict(bomFormat='CycloneDX', specVersion='1.6', version=1, components=components)
    if candidate:
        bom['metadata'] = dict(component=dict(type='application', name='JD-2J', version=CANDIDATE))
        settings['candidate'] = CANDIDATE
    files['sbom.json'] = encoded(bom)
    project = 'https://' + PROJECT
    files['provenance.json'] = encoded(
        dict(
            _type='https://in-toto.io/Statement/v1',
            subject=subjects,
            predicateType='https://slsa.dev/provenance/v1',
            predicate=dict(
                buildDefinition=dict(
                    buildType=project + '/tools/distribution/v1',
                    externalParameters=settings,
                    resolvedDependencies=[
                        dict(uri='git+' + project + '.git', digest=dict(gitCommit=head)),
                        dict(name='Go', uri='https://go.dev/dl/#' + compiler),
                    ],
                ),
                runDetails=dict(builder=dict(id=project + '/tools/distribution')),
            ),
        )
    )
    return files


def inspect_binaries(binaries, head, target, *, candidate=False):
    hashes = {}
    files = {}
    suffix = '.exe' if target == 'windows' else ''
    toolchains = set()
    modules = {}
    for key, path in PROGRAMS.items():
        exe = binaries[key]
        name = Path(path).name + suffix
        try:
            info = json.loads(
                subprocess.check_output(
                    ['go', 'version', '-m', '-json', exe], stderr=subprocess.PIPE, timeout=30
                )
            )
        except (subprocess.CalledProcessError, json.JSONDecodeError) as error:
            raise ValueError('unknown Go binary') from error
        flags = {s['Key']: s['Value'] for s in info['Settings']}
        if (
            info['Path'] != PROJECT + '/' + path
            or flags.get('vcs') != 'git'
            or flags.get('vcs.revision') != head
            or flags.get('vcs.modified') != 'false'
            or flags.get('-trimpath') != 'true'
            or flags['GOOS'] != target
            or flags.get('-tags', '')
            != (DESKTOP_TAGS + (',gtk3' if target == 'linux' else '') if key == 'desktop' else '')
            or flags['CGO_ENABLED'] != cgo(key, target)
        ):
            raise ValueError('unexpected binary')
        if candidate and key in ('native', 'desktop') and target == 'darwin':
            verify_macos_target(exe)
        toolchains.add((info['GoVersion'], flags['GOARCH']))
        for dep in info['Deps']:
            if dep.get('Replace'):
                if (
                    key != 'desktop'
                    or dep['Path'] != PROJECT
                    or dep['Replace']['Path'].replace('\\', '/') != '../..'
                ):
                    raise ValueError('unknown local dependency')
                continue
            key_mod = (dep['Path'], dep['Version'])
            if (
                not dep.get('Sum', '').startswith('h1:')
                or modules.setdefault(key_mod, dep['Sum']) != dep['Sum']
            ):
                raise ValueError('missing or inconsistent module sum')
        content = files[name] = exe.read_bytes()
        hashes[name] = sha256(content).hexdigest()
    if len(toolchains) != 1 or not modules:
        raise ValueError('unexpected toolchain mix')
    compiler, arch = toolchains.pop()
    files.update(records(head, hashes, compiler, modules, target, arch, candidate))
    return files, arch


def verify_records(archive, head, target, arch, *, candidate=False):
    suffix = '.exe' if target == 'windows' else ''
    with tempfile.TemporaryDirectory() as tmp:
        binaries = {}
        for key, path in PROGRAMS.items():
            exe = Path(tmp) / (Path(path).name + suffix)
            exe.write_bytes(archive.read(exe.name))
            binaries[key] = exe
        files, actual = inspect_binaries(binaries, head, target, candidate=candidate)
        if arch != actual or any(
            archive.read(name) != files[name] for name in ('provenance.json', 'sbom.json')
        ):
            raise ValueError('inconsistent build records')


def write_zip(archive, files, *, mode='x'):
    with ZipFile(archive, mode) as z:
        for name, content in sorted(files.items()):
            entry = ZipInfo(name)
            entry.create_system = 3
            entry.external_attr = (
                0o100644 if name in {'NOTICE.txt', 'sbom.json', 'provenance.json'} else 0o100755
            ) << 16
            z.writestr(entry, content)


def package(binaries, output, head):
    if ROOT in output.resolve().parents or output.resolve() == ROOT or not re.fullmatch('[a-f0-9]{40}', head):
        raise ValueError('invalid destination or build revision')
    if output.exists():
        raise FileExistsError('use a new output directory')
    files, arch = inspect_binaries(binaries, head, PLATFORM, candidate=True)
    files['NOTICE.txt'] = NOTICE.encode()
    filename = f'jd2j-{PLATFORM}-{arch}.zip'
    output.mkdir(mode=0o700)
    archive = output / filename
    write_zip(archive, files)
    receipt = output / (filename + '.sha256')
    receipt.write_bytes((sha256(archive.read_bytes()).hexdigest() + '  ' + filename + '\n').encode())
    return archive, receipt


def draft(directory, signed, tag, head, *, verifier, public, reviewer):
    """Return a proposed draft command after exact asset review. Never execute it."""
    if not re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', tag):
        raise ValueError('invalid release tag')
    if (
        not re.fullmatch('[0-9a-f]{40}', head)
        or not re.fullmatch('[0-9a-f]{64}', public)
        or not re.fullmatch('[0-9a-f]{64}', reviewer)
        or reviewer == public
    ):
        raise ValueError('independent trust anchors and a reviewed tag commit are required')
    subprocess.run([verifier, 'verify-review', '-key', reviewer], input=signed, check=True, timeout=15)
    reviewed = json.loads(signed[64:])
    approvals = reviewed['files']
    if signed[64:] != encoded(dict(tag=tag, head=head, key=public, files=approvals)):
        raise ValueError('different tag, commit or build key')
    verify(directory, approvals)
    if any(row['review_commit'] != head for row in approvals.values()):
        raise ValueError('different reviewed commit')
    if any(row['license'] not in ('MIT', 'Apache-2.0') for row in approvals.values()):
        raise ValueError('unsupported distribution license')
    assets = []
    for target in ('darwin', 'linux', 'windows'):
        names = list(directory.glob(f'jd2j-{target}-*.zip'))
        if len(names) != 1 or not re.fullmatch(r'jd2j-[a-z]+-(amd64|arm64)\.zip', names[0].name):
            raise ValueError('missing or ambiguous platform')
        archive = names[0]
        receipt = archive.with_name(archive.name + '.sha256')
        signature = receipt.with_name(receipt.name + '.sig')
        digest = sha256(archive.read_bytes()).hexdigest()
        if (
            receipt.read_bytes() != (digest + '  ' + archive.name + '\n').encode()
            or signature.stat().st_size != 64
        ):
            raise ValueError('invalid detached evidence')
        subprocess.run([verifier, 'verify', '-key', public, archive], check=True, timeout=90)
        with ZipFile(archive) as package_file:
            suffix = '.exe' if target == 'windows' else ''
            programs = {Path(p).name + suffix for p in PROGRAMS.values()}
            records = {'NOTICE.txt', 'provenance.json', 'sbom.json'}
            if sorted(package_file.namelist()) != sorted(programs | records):
                raise ValueError('unexpected archive members')
            for item in package_file.infolist():
                executable = item.filename in programs
                if item.file_size > (128 << 20 if executable else 1 << 20) or item.external_attr >> 16 != (
                    0o100755 if executable else 0o100644
                ):
                    raise ValueError('invalid archive entry')
            notice = package_file.read('NOTICE.txt').decode().strip()
            if not notice or 'No redistribution approval' in notice:
                raise ValueError('internal build')
            verify_records(package_file, head, target, archive.stem.split('-')[-1])
        assets.extend([archive, receipt, signature])
    if {x.name for x in assets} != set(approvals):
        raise ValueError('extra release assets')
    return [
        'gh',
        'release',
        'create',
        tag,
        '--repo',
        'geekjapan/JD-2J',
        '--verify-tag',
        '--draft',
        '--title',
        tag,
        '--notes',
        'See the signed checksums and the included NOTICE.',
        *(str(x.resolve()) for x in assets),
    ]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('output', type=Path)
    parser.add_argument('--draft-plan', metavar='SIGNED_REVIEW', type=Path)
    parser.add_argument('--verifier', type=Path)
    parser.add_argument('--tag')
    parser.add_argument('--public')
    parser.add_argument('--reviewer')
    args = parser.parse_args()
    if args.draft_plan:
        if not all((args.verifier, args.public, args.reviewer, args.tag)) or not re.fullmatch(
            r'v[0-9]+\.[0-9]+\.[0-9]+', args.tag
        ):
            parser.error('supply verifier, independent public keys and a reviewed tag')
        head = subprocess.check_output(
            ['git', 'rev-parse', '--verify', f'refs/tags/{args.tag}^{{commit}}'], cwd=ROOT, text=True
        ).strip()
        cmd = draft(
            args.output,
            args.draft_plan.read_bytes(),
            args.tag,
            head,
            verifier=args.verifier.resolve(strict=True),
            public=args.public,
            reviewer=args.reviewer,
        )
        print(json.dumps(cmd))
        return
    if subprocess.check_output(['git', 'status', '--porcelain'], cwd=ROOT):
        raise ValueError('build from a clean checkout')
    head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=ROOT, text=True).strip()
    with tempfile.TemporaryDirectory() as tmp:
        archive, _ = package(build(Path(tmp)), args.output, head)
        print(archive.name, 'local only, unsigned, distribution blocked')


if __name__ == '__main__':
    main()
