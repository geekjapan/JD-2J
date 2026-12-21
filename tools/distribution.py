"""Build a portable archive outside the checkout. Nothing here signs, tags or uploads it."""

import argparse
from hashlib import file_digest, sha256
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from zipfile import ZipFile, ZipInfo

from tools import notices, release_inputs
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
RECORDS = {'NOTICE.txt', 'LICENSE.txt', 'THIRD-PARTY.txt', 'inventory.json', 'sbom.json', 'provenance.json'}
NOTICE = (
    'Apache-2.0 applies only to original JD-2J work owned by its licensor. See LICENSE.txt.\n'
    'Third-party components retain their own terms. See THIRD-PARTY.txt and inventory.json.\n'
    'No upstream JDownloader code, converted plugins or Java runtime are bundled.\n'
    'See sbom.json for linked Go modules. System components are provided by the OS.\n'
    'The native window uses Cocoa on macOS, Win32 on Windows, or GTK 3 on Linux.\n'
    'Linux GUI builds using Ubuntu amd64v3 packages require an x86-64-v3 CPU.\n'
    'Windows builds using MinGW-Builds require the Universal CRT from Windows.\n'
    'On Windows, MinGW-Builds libiconv COPYING matches the GNU GPL version 3 text (GCC COPYING3) in THIRD-PARTY.txt.\n'
    'The GCC Runtime Library Exception concerns only files covered by that exception.\n'
    'The desktop requires WebView2 on Windows, WebKit on macOS, or GTK 3 and WebKitGTK 4.1 on Linux.\n'
)


def notice(version):
    status = ' Internal verification only. No redistribution approval.' if version == CANDIDATE else ''
    return (f'JD-2J {version}.{status}\n' + NOTICE).encode()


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
                env=release_inputs.build_environment(),
                check=True,
                timeout=600,
            )


def build(folder):
    verify_modules()
    common = release_inputs.build_environment()
    cache = folder / 'cache'
    cache.mkdir(mode=0o700)
    common['GOCACHE'] = str(cache.resolve())
    binaries, static = {}, dict(toolchain=release_inputs.toolchain(PLATFORM, common), programs={})
    for key, path in PROGRAMS.items():
        target = folder / (Path(path).name + EXE)
        desktop = key == 'desktop'
        env = dict(common, CGO_ENABLED=cgo(key, PLATFORM))
        extra = []
        if desktop:
            extra = ['-tags', DESKTOP_TAGS + (',gtk3' if PLATFORM == 'linux' else '')]
        if desktop or key == 'native':
            flags = '-s -w' + (' -H windowsgui' if EXE else '')
            if env['CGO_ENABLED'] == '1':
                flags += ' -v -linkmode external -extldflags=-Wl,-t'
                if PLATFORM == 'darwin':
                    settings = gui_environment()
                    for name in ('CGO_CFLAGS', 'CGO_LDFLAGS'):
                        env[name] = settings[name]
                env['CGO_CFLAGS'] = env.get('CGO_CFLAGS', '-O2 -g') + ' -H'
                env['CGO_CXXFLAGS'] = '-O2 -g -H'
            extra += ['-ldflags', flags]
        cwd = ROOT / path if desktop else ROOT
        trace = subprocess.check_output(
            [*BASE, *extra, '-o', target, '.' if desktop else './' + path],
            cwd=cwd, env=env, stderr=subprocess.STDOUT, timeout=600,
        )
        if env['CGO_ENABLED'] == '1':
            static['programs'][key] = release_inputs.link_inputs(trace.decode(), cwd)
        binaries[key] = target
    return binaries, static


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
    cache = Path(subprocess.check_output(['go', 'env', 'GOMODCACHE'], text=True, timeout=15,
                                         env=release_inputs.build_environment()).strip())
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


def source_inventory(target, arch):
    tags = DESKTOP_TAGS + (',gtk3' if target == 'linux' else '')
    builds = {
        key: (ROOT / path if key == 'desktop' else ROOT,
              ['-tags', tags, '.'] if key == 'desktop' else ['./' + path], cgo(key, target))
        for key, path in PROGRAMS.items()
    }
    return release_inputs.selected(ROOT, PROJECT, builds, target, arch)


def materials(compiler, modules, target, arch, binaries, linked, native):
    reviewed = candidate_dependencies(compiler, modules, target)
    graph, assets = source_inventory(target, arch)
    pin = json.loads((ROOT / 'tools/candidate-inputs.json').read_bytes())[target]
    if (pin['arch'] != arch or pin['sha256'] != sha256(encoded(graph)).hexdigest()
            or graph['modules'] != dict(modules.keys())):
        raise ValueError('unreviewed build inputs')
    for key, packages in graph['programs'].items():
        selected = {graph['packages'][p]['origin'] for p in packages} - {'Go', 'JD-2J'}
        if selected != linked[key]:
            raise ValueError('linked modules differ from selected inputs')
    files, sources = notices.texts(reviewed, target)
    # Keep declarations separate from bytes retained by the linker.
    retained = {name: sorted(exe for exe, body in binaries.items() if data in body) for name, data in assets.items()}
    if sha256(encoded(retained)).hexdigest() != pin['retained']:
        raise ValueError('embedded bytes differ from review')
    profile = sha256(encoded(native)).hexdigest()
    if profile not in pin['native'] or not set(pin['runtime_notices']).issubset(sources):
        raise ValueError('unreviewed native inputs or missing notices: ' + profile)
    files['inventory.json'] = encoded(dict(schema='jd2j/inputs/1', inputs=graph, notices=sources, present=retained,
                                           native=native, runtime_notices=pin['runtime_notices']))
    return files, reviewed


def records(head, binaries, compiler, modules, target, arch, version, linked, native):
    if not re.fullmatch(r'go[0-9]+\.[0-9]+\.[0-9]+', compiler) or not modules:
        raise ValueError('unidentified build dependencies')
    if not all(
        name and version and re.fullmatch(r'h1:[a-zA-Z0-9/+]{43}=', checksum)
        for (name, version), checksum in modules.items()
    ):
        raise ValueError('missing Go checksum')
    files, reviewed = materials(compiler, modules, target, arch, binaries, linked, native)
    files['NOTICE.txt'] = notice(version)
    subjects, components, settings = [], [], {}
    for name, body in sorted(binaries.items()):
        digest = sha256(body).hexdigest()
        program = name.removesuffix('.exe')
        flags = dict(GOOS=target, GOARCH=arch, CGO_ENABLED=cgo(program, target))
        flags['-trimpath'] = 'true'
        if program == 'desktop':
            flags['-tags'] = DESKTOP_TAGS + (',gtk3' if target == 'linux' else '')
        if program in ('native', 'desktop') and target == 'darwin':
            flags['macosDeploymentTarget'] = MACOS_TARGET
        settings[name] = flags
        subjects.append(dict(name=name, digest=dict(sha256=digest)))
        components.append(
            dict(type='application', name=name, version=head, hashes=[dict(alg='SHA-256', content=digest)])
        )
    components.append(dict(type='framework', name='Go', version=compiler, licenses=[dict(license=dict(id='BSD-3-Clause'))]))
    for (mod, ver), checksum in sorted(modules.items()):
        row = reviewed[mod, ver]
        properties = [
            dict(name='go:h1', value=checksum),
            dict(name='jd2j:primary-license', value=row['primary']),
            dict(name='jd2j:notice-inventory-sha256', value=sha256(encoded(row['files'])).hexdigest()),
        ]
        components.append(dict(type='library', name=mod, version=ver, properties=properties))
    for name, data in sorted(files.items()):
        components.append(dict(type='file', name=name, hashes=[dict(alg='SHA-256', content=sha256(data).hexdigest())]))
    product = dict(type='application', name='JD-2J', version=version, properties=[
        dict(name='jd2j:original-work-license', value='Apache-2.0'),
        dict(name='jd2j:third-party-terms', value='THIRD-PARTY.txt'),
    ])
    bom = dict(bomFormat='CycloneDX', specVersion='1.6', version=1, components=components, metadata=dict(component=product))
    settings['candidate' if version == CANDIDATE else 'release'] = version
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


def inspect_binaries(binaries, head, target, *, static, version=CANDIDATE):
    files = {}
    suffix = '.exe' if target == 'windows' else ''
    toolchains = set()
    modules, linked = {}, {}
    for key, path in PROGRAMS.items():
        exe = binaries[key]
        name = Path(path).name + suffix
        if exe.name != name:
            raise ValueError('unexpected executable name')
        try:
            info = json.loads(
                subprocess.check_output(
                    ['go', 'version', '-m', '-json', exe], stderr=subprocess.PIPE, timeout=30,
                    env=release_inputs.build_environment()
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
            or flags.get('-buildmode') != 'exe' or flags.get('-compiler') != 'gc'
            or flags.get('GOAMD64' if flags['GOARCH'] == 'amd64' else 'GOARM64')
            != ('v1' if flags['GOARCH'] == 'amd64' else 'v8.0')
            or any(k in flags for k in ('-race', '-asan', '-msan', 'GOEXPERIMENT', 'GOFIPS140', '-overlay'))
            or flags['GOOS'] != target
            or flags.get('-tags', '')
            != (DESKTOP_TAGS + (',gtk3' if target == 'linux' else '') if key == 'desktop' else '')
            or flags['CGO_ENABLED'] != cgo(key, target)
        ):
            raise ValueError('unexpected binary')
        if key in ('native', 'desktop') and target == 'darwin':
            verify_macos_target(exe)
        toolchains.add((info['GoVersion'], flags['GOARCH']))
        linked[key] = set()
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
            linked[key].add('@'.join(key_mod))
            if (
                not dep.get('Sum', '').startswith('h1:')
                or modules.setdefault(key_mod, dep['Sum']) != dep['Sum']
            ):
                raise ValueError('missing or inconsistent module sum')
        files[name] = exe.read_bytes()
    if len(toolchains) != 1 or not modules:
        raise ValueError('unexpected toolchain mix')
    compiler, arch = toolchains.pop()
    native = dict(static=static, imports=release_inputs.imports(ROOT, binaries, target))
    files.update(records(head, files, compiler, modules, target, arch, version, linked, native))
    return files, arch


def verify_records(archive, head, target, arch, *, version=CANDIDATE):
    suffix = '.exe' if target == 'windows' else ''
    programs = {Path(p).name + suffix for p in PROGRAMS.values()}
    if sorted(archive.namelist()) != sorted(programs | RECORDS):
        raise ValueError('unexpected archive members')
    for item in archive.infolist():
        limit = (128 if item.filename in programs else 2) << 20
        if item.compress_type != 0 or not 0 < item.file_size <= limit or item.compress_size != item.file_size:
            raise ValueError('invalid archive entry')
    with tempfile.TemporaryDirectory() as tmp:
        binaries = {}
        for key, path in PROGRAMS.items():
            exe = Path(tmp) / (Path(path).name + suffix)
            exe.write_bytes(archive.read(exe.name))
            binaries[key] = exe
        try:
            static = json.loads(archive.read('inventory.json'))['native']['static']
        except (KeyError, TypeError) as error:
            raise ValueError('missing native inventory') from error
        files, actual = inspect_binaries(binaries, head, target, static=static, version=version)
        if arch != actual or any(archive.read(name) != files[name] for name in RECORDS):
            raise ValueError('inconsistent build records')
        # Re-encode to reject hidden data, alternate local headers, unsafe modes and trailing bytes.
        copy = Path(tmp) / 'expected.zip'
        write_zip(copy, files)
        with copy.open('rb') as expected:
            archive.fp.seek(0)
            if file_digest(archive.fp, 'sha256').digest() != file_digest(expected, 'sha256').digest():
                raise ValueError('noncanonical archive')


def write_zip(archive, files, *, mode='x'):
    with ZipFile(archive, mode) as z:
        for name, content in sorted(files.items()):
            entry = ZipInfo(name)
            entry.create_system = 3
            entry.external_attr = (
                0o100644 if name in RECORDS else 0o100755
            ) << 16
            z.writestr(entry, content)


def package(binaries, output, head, *, static, version=CANDIDATE):
    if version != CANDIDATE and not re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', version):
        raise ValueError('invalid release tag')
    if ROOT in output.resolve().parents or output.resolve() == ROOT or not re.fullmatch('[a-f0-9]{40}', head):
        raise ValueError('invalid destination or build revision')
    if output.exists():
        raise FileExistsError('use a new output directory')
    files, arch = inspect_binaries(binaries, head, PLATFORM, static=static, version=version)
    filename = f'jd2j-{PLATFORM}-{arch}.zip'
    output.mkdir(mode=0o700)
    archive = output / filename
    write_zip(archive, files)
    receipt = output / (filename + '.sha256')
    receipt.write_bytes((sha256(archive.read_bytes()).hexdigest() + '  ' + filename + '\n').encode())
    return archive, receipt


def checkout(tag=None):
    if subprocess.check_output(['git', 'status', '--porcelain'], cwd=ROOT):
        raise ValueError('build from a clean checkout')
    head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=ROOT, text=True).strip()
    if tag is not None:
        if not re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', tag):
            raise ValueError('invalid release tag')
        revision = subprocess.check_output(
            ['git', 'rev-parse', '--verify', f'refs/tags/{tag}^{{commit}}'], cwd=ROOT, text=True
        ).strip()
        if head != revision:
            raise ValueError('review the exact tag checkout')
    return head


def build_reports(directory):
    """Obtain the independent rebuild records separately from the signed files."""
    names = {osname + '.json' for osname in ('darwin', 'linux', 'windows')}
    if directory.is_symlink() or {f.name for f in directory.iterdir()} != names:
        raise ValueError('expected three trusted build reports')
    reports = {}
    for name in names:
        source = directory / name
        if source.is_symlink() or not source.is_file() or source.stat().st_size > 65536:
            raise ValueError('invalid build report')
        reports[source.stem] = json.loads(source.read_bytes())
    return reports


def check_build(record, name, digest, tag, head):
    if (record.get('name') != name or record.get('sha256') != digest
            or record.get('commit') != head or record.get('candidate') != tag
            or record.get('repeat') is not True or type(record.get('host_tested')) is not bool
            or tag != CANDIDATE and not record['host_tested']):
        raise ValueError('archive differs from independent build or lacks host verification')


def check_set(directory, signed, tag, head, *, verifier, public, reviewer, reports):
    """Check all nine files offline, with explicit approval scoped to this candidate or release."""
    if tag != CANDIDATE and not re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', tag):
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
    if len(approvals) != 9 or {p.name for p in directory.iterdir()} != set(approvals):
        raise ValueError('unexpected asset set')
    for item in directory.iterdir():
        limit = 650 << 20 if item.name.endswith('.zip') else 128
        if item.is_symlink() or not item.is_file() or not 0 < item.stat().st_size <= limit:
            raise ValueError('invalid release file')
    verify(directory, approvals)
    if any(row['review_commit'] != head for row in approvals.values()):
        raise ValueError('different reviewed commit')
    if any(row['license'] != 'Apache-2.0' or row.get('license_scope') != 'original-work' for row in approvals.values()):
        raise ValueError('unsupported distribution license')
    assets = []
    if set(reports) != {'darwin', 'linux', 'windows'}:
        raise ValueError('missing build report')
    for target in ('darwin', 'linux', 'windows'):
        names = list(directory.glob(f'jd2j-{target}-*.zip'))
        if len(names) != 1 or not re.fullmatch(r'jd2j-[a-z]+-(amd64|arm64)\.zip', names[0].name):
            raise ValueError('missing or ambiguous platform')
        archive = names[0]
        receipt = archive.with_name(archive.name + '.sha256')
        signature = receipt.with_name(receipt.name + '.sig')
        with archive.open('rb') as stream:
            digest = file_digest(stream, 'sha256').hexdigest()
        check_build(reports[target], archive.name, digest, tag, head)
        if (
            receipt.read_bytes() != (digest + '  ' + archive.name + '\n').encode()
            or signature.stat().st_size != 64
        ):
            raise ValueError('invalid detached evidence')
        subprocess.run([verifier, 'verify', '-key', public, archive], check=True, timeout=90)
        with ZipFile(archive) as package_file:
            verify_records(package_file, head, target, archive.stem.split('-')[-1], version=tag)
        assets.extend([archive, receipt, signature])
    if {x.name for x in assets} != set(approvals):
        raise ValueError('extra release assets')
    return assets


def draft(directory, signed, tag, head, *, verifier, public, reviewer, reports):
    """Return a proposed draft command after exact asset review. Never execute it."""
    if tag == CANDIDATE:
        raise ValueError('internal build')
    assets = check_set(directory, signed, tag, head, verifier=verifier, public=public, reviewer=reviewer, reports=reports)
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
    parser.add_argument('--reports', type=Path)
    parser.add_argument('--tag')
    parser.add_argument('--public')
    parser.add_argument('--reviewer')
    args = parser.parse_args()
    head = checkout(args.tag)
    if args.draft_plan:
        if not all((args.verifier, args.public, args.reviewer, args.tag, args.reports)):
            parser.error('supply verifier, independent public keys, rebuild reports and a reviewed tag')
        cmd = draft(
            args.output,
            args.draft_plan.read_bytes(),
            args.tag,
            head,
            verifier=args.verifier.resolve(strict=True),
            public=args.public,
            reviewer=args.reviewer,
            reports=build_reports(args.reports),
        )
        print(json.dumps(cmd))
        return
    if any((args.verifier, args.public, args.reviewer, args.reports)):
        parser.error('review arguments require --draft-plan')
    with tempfile.TemporaryDirectory() as tmp:
        programs, static = build(Path(tmp))
        archive, _ = package(programs, args.output, head, static=static, version=args.tag or CANDIDATE)
        print(archive.name, 'local only, unsigned, distribution blocked')


if __name__ == '__main__':
    main()
