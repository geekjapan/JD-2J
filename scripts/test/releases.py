"""Exercise real local archive bytes and an isolated, synthetic three-platform release rehearsal."""

import argparse
from base64 import b64decode, b64encode
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
import shutil
import sys
import tempfile
import unittest
from unittest.mock import patch
from zipfile import ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from interface import channel, fixture, native_environment, test_clients
from native import exercise, verify_native
from tools.distribution import (
    EXE,
    CANDIDATE,
    PROGRAMS,
    ROOT,
    PLATFORM,
    RECORDS,
    notice,
    build,
    checkout,
    release_inputs,
    cgo,
    draft,
    encoded,
    package,
    inspect_binaries,
    write_zip,
    DESKTOP_TAGS,
    BASE,
    verify_records,
)
from tools.m0.mirror import files
from tools.m0.release_gate import verify


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def signatures(messages):
    data = b''.join(b64encode(m) + b'\n' for m in messages)
    output = subprocess.check_output(
        ['go', 'run', '-tags', 'signing_fixture', './tests/signing'], cwd=ROOT, input=data, timeout=120
    ).splitlines()
    return output[0].decode(), [b64decode(s, validate=True) for s in output[1:]]


def sign(receipts):
    public, values = signatures([b'JD-2J archive v1\n' + p.read_bytes() for p in receipts])
    for path, sig in zip(receipts, values, strict=True):
        path.with_name(path.name + '.sig').write_bytes(sig)
    return public


def approve_test_set(folder, tag, head, key, license_id='Apache-2.0', scope='original-work'):
    rows = {
        name: dict(sha256=digest, review_commit=head, license=license_id, license_scope=scope, decision='ALLOW')
        for name, digest in files(folder).items()
    }
    raw = encoded(dict(tag=tag, head=head, key=key, files=rows))
    reviewer, sigs = signatures([b'JD-2J review v1\n' + raw])
    return reviewer, sigs[0] + raw


def inert_materials(compiler, modules, target, arch, binaries, linked, native):
    # Only the command-planning fixtures use this independent two-module source inventory.
    require({m for m, _ in modules} == {'github.com/dustin/go-humanize', 'golang.org/x/net'}, 'fixture dependencies')
    catalogue = json.loads((ROOT / 'tools/candidate-dependencies.json').read_bytes())
    records = {key: catalogue[key[0]] for key in modules}
    return {
        'LICENSE.txt': (ROOT / 'LICENSE').read_bytes(),
        'THIRD-PARTY.txt': b'Inert command test only.\n',
        'inventory.json': encoded(dict(target=target, arch=arch, compiler=compiler, files=sorted(binaries), native=native)),
    }, records


@patch('tools.distribution.materials', inert_materials)
@patch('tools.distribution.verify_macos_target', lambda _: None)
def rehearsal(folder, verifier):
    folder.mkdir()
    source = folder.parent / 'sample'
    source.mkdir()
    for name in ('go.mod', 'go.sum'):
        shutil.copyfile(ROOT / name, source / name)
    for path in PROGRAMS.values():
        package_dir = source / path
        package_dir.mkdir(parents=True)
        (package_dir / 'main.go').write_text(
            'package main\nimport _ "golang.org/x/net/html/atom"\nimport _ "github.com/dustin/go-humanize"\nfunc main() {}\n',
            encoding='utf-8',
        )
    # Isolate fixture history and identity from the user's Git configuration.
    clean = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}
    clean.update(
        GIT_CONFIG_NOSYSTEM='1',
        GIT_CONFIG_GLOBAL=os.devnull,
        GIT_AUTHOR_NAME='Fixture',
        GIT_COMMITTER_NAME='Fixture',
        GIT_AUTHOR_EMAIL='noreply@github.com',
        GIT_COMMITTER_EMAIL='noreply@github.com',
        GIT_AUTHOR_DATE='2000-01-01T00:00:00Z',
        GIT_COMMITTER_DATE='2000-01-01T00:00:00Z',
    )

    def git(*args):
        return subprocess.check_output(['git', *args], cwd=source, env=clean, text=True, timeout=15).strip()

    git('init', '--quiet', '--template=')
    git('add', '--', 'go.mod', 'go.sum', 'cmd', 'frontend')
    git('commit', '--quiet', '-m', 'Inert cross-build fixtures')
    head = git('rev-parse', 'HEAD')
    # Cross-built, inert fixtures exercise real executable headers without publishing the application.
    samples_by_os = {}
    for platform in ('darwin', 'linux', 'windows'):
        binaries = {}
        platform_dir = folder.parent / platform
        platform_dir.mkdir()
        suffix = '.exe' if platform == 'windows' else ''
        for key, path in PROGRAMS.items():
            exe = platform_dir / (Path(path).name + suffix)
            desktop = key == 'desktop'
            tags = DESKTOP_TAGS + (',gtk3' if platform == 'linux' else '')
            env = dict(
                clean, GOOS=platform, GOARCH='amd64', CGO_ENABLED=cgo(key, platform)
            )
            subprocess.run(
                [*BASE, *(['-tags', tags] if desktop else []), '-o', exe, './' + path],
                cwd=source,
                env=env,
                check=True,
                timeout=240,
            )
            binaries[key] = exe
        data, arch = inspect_binaries(binaries, head, platform, static={}, version='v0.0.0')
        require(arch == 'amd64', 'wrong architecture')
        samples_by_os[platform] = data

    def alternative(name):
        exe = folder.parent / name
        subprocess.run(
            [*BASE, '-o', exe, './cmd/jd2j'],
            cwd=source,
            env=dict(clean, GOOS='darwin', GOARCH='amd64', CGO_ENABLED='0'),
            check=True,
            timeout=240,
        )
        return exe.read_bytes()

    with (source / 'cmd/jd2j/main.go').open('a', encoding='utf-8') as output:
        output.write('\n')
    dirty = alternative('uncommitted')
    git('commit', '-am', 'Other revision', '--quiet')
    different = alternative('other-revision')

    reports = {}

    def samples(other, omit=None):
        checks = []
        for platform, mock in samples_by_os.items():
            item = folder / f'jd2j-{platform}-amd64.zip'
            bom = json.loads(mock['sbom.json'])
            proof = json.loads(mock['provenance.json'])
            meta = proof['predicate']['buildDefinition']
            if platform == 'windows':
                meta['resolvedDependencies'][0]['digest']['gitCommit'] = other
            if omit in ('framework', 'library'):
                rows = bom['components']
                rows.remove(next(c for c in rows if c['type'] == omit))
                if omit == 'library':
                    require(any(c['type'] == omit for c in rows), 'expected two linked modules')
            elif omit == 'runDetails':
                del proof['predicate'][omit]
            elif omit == 'buildType':
                del meta[omit]
            entries = mock | {
                'sbom.json': encoded(bom),
                'provenance.json': encoded(proof),
            }
            if omit in RECORDS:
                entries[omit] = b'unreviewed text'
            elif omit == 'missing':
                del entries['THIRD-PARTY.txt']
            elif omit == 'extra':
                entries['unexpected'] = b'extra'
            if platform == 'darwin' and omit in ('platform', 'program', 'commit', 'dirty'):
                entries['jd2j'] = {
                    'platform': samples_by_os['linux']['jd2j'],
                    'program': b'not a Go binary',
                    'commit': different,
                    'dirty': dirty,
                }[omit]
                digest = sha256(entries['jd2j']).hexdigest()
                next(c for c in bom['components'] if c['name'] == 'jd2j')['hashes'][0]['content'] = digest
                next(c for c in proof['subject'] if c['name'] == 'jd2j')['digest']['sha256'] = digest
                entries.update({'sbom.json': encoded(bom), 'provenance.json': encoded(proof)})
            write_zip(item, entries, mode='w')
            receipt = item.with_name(item.name + '.sha256')
            receipt.write_bytes((sha256(item.read_bytes()).hexdigest() + '  ' + item.name + '\n').encode())
            reports[platform] = dict(commit=head, candidate='v0.0.0', host_tested=True, repeat=True,
                                     name=item.name, sha256=receipt.read_text().split()[0])
            checks.append(receipt)
        return sign(checks)

    def review(key, license_id='Apache-2.0'):
        return approve_test_set(folder, 'v0.0.0', head, key, license_id)

    def simulate(key, record, tag='v0.0.0'):
        reviewer, signed = record
        return draft(folder, signed, tag, head, verifier=verifier, public=key, reviewer=reviewer, reports=reports)

    def rejects(*args):
        try:
            simulate(*args)
        except (ValueError, subprocess.CalledProcessError):
            return
        raise RuntimeError('bad candidate accepted')

    mixed = samples('0' * 40)
    rejects(mixed, review(mixed))
    for field in [
        'NOTICE.txt',
        'LICENSE.txt',
        'THIRD-PARTY.txt',
        'inventory.json',
        'missing',
        'extra',
        'framework',
        'library',
        'runDetails',
        'buildType',
        'platform',
        'program',
        'commit',
        'dirty',
    ]:
        incomplete = samples(head, omit=field)
        rejects(incomplete, review(incomplete))
    key = samples(head)
    for unresolved in ('MIT', 'UNKNOWN', ' noassertion ', 'None', None, '', 'unreviewed'):
        rejects(key, review(key, unresolved))
    rejects(key, approve_test_set(folder, 'v0.0.0', head, key, scope='all'))
    record = review(key)
    cmd = simulate(key, record)
    for field, bad in [('commit', '0' * 40), ('sha256', '0' * 64), ('host_tested', False), ('repeat', False),
                       ('candidate', CANDIDATE), ('name', reports['linux']['name'])]:
        with patch.dict(reports['darwin'], {field: bad}):
            rejects(key, record)
    rejects(key, record, 'v0.0.1')
    rejects(key, (record[0], bytes(64) + record[1][64:]))
    rejects(key, (key, record[1]))
    require(
        cmd[:4] == ['gh', 'release', 'create', 'v0.0.0']
        and '--draft' in cmd
        and '--verify-tag' in cmd
        and {Path(p).name for p in cmd[-9:]} == set(files(folder)),
        'invalid draft command',
    )
    flags = subprocess.check_output(
        ['gh', 'release', 'create', '--help'], text=True, encoding='utf-8', timeout=15
    )
    require(all(x in flags for x in cmd if x.startswith('--')), 'unsupported release flag')
    (folder / 'jd2j-darwin-amd64.zip.sha256.sig').write_bytes(bytes(64))
    rejects(key, review(key))


def check_updates(binaries):
    sys.path.insert(0, str(ROOT / 'tests/compiler'))
    from test_distribution import Distribution, ORIGIN

    class Extracted(Distribution):
        candidate = binaries['pluginctl']

        def exercise(self, runtime):
            super().exercise(runtime)
            self.check_plan(runtime, 'stable-', self.public, '3')
            self.check_plan(runtime, 'queue-', self.next_key, '5')
            print(f'packaged-plan {runtime} rollback=3 discard=ok jobs=0 rotated=5', flush=True)

        def check_plan(self, runtime, prefix, public, sequence):
            folder = self.root / (prefix + runtime)
            slot = 'fixture-mapper.' + runtime
            env = dict(os.environ, PATH='', JAVA_HOME='')
            args = [binaries['daemon'], '-dir', folder, '-crawler', f'{slot},{ORIGIN},{public}']
            with channel(args, folder, env) as daemon:
                with channel([binaries['cli'], 'remote', daemon.line()], folder, env) as peer:
                    daemon.grant(json.loads(peer.line())['code'])
                    self.assertEqual(json.loads(peer.line()), {'role': 'admin'})
                    self.assertEqual(peer.command('settings')['crawlers'], {slot: ORIGIN})
                    plan = peer.command('plan ' + json.dumps(dict(url=ORIGIN + '/old/check', plugin=slot)))
                    self.assertEqual((plan['origin'], plan['plugin'], plan['sequence']), (ORIGIN, slot, sequence))
                    self.assertEqual((plan['method'], plan['parts'], plan['resume']), ('GET', 1, False))
                    self.assertNotIn('url', plan)
                    self.assertEqual(peer.command('discard'), {})
                    self.assertEqual(peer.command('list'), [])
                    peer.send('quit')
                    self.assertEqual(peer.proc.wait(timeout=10), 0)
                daemon.send('stop')
                self.assertEqual(daemon.proc.wait(timeout=15), 0)

    suite = unittest.TestSuite([Extracted('test_crawler_registry')])
    result = unittest.TextTestRunner().run(suite)
    require(result.wasSuccessful() and result.testsRun == 1 and not result.skipped, 'candidate update failed')


def unpack(root, archive, head, version):
    folder = root / 'extracted'
    folder.mkdir(mode=0o700)
    executables = {Path(p).name + EXE for p in PROGRAMS.values()}
    with ZipFile(archive) as z:
        require(
            sorted(z.namelist()) == sorted(executables | RECORDS),
            'unknown archive member',
        )
        verify_records(z, head, PLATFORM, archive.stem.split('-')[-1], version=version)
        try:
            other = CANDIDATE if version != CANDIDATE else 'v0.1.0'
            verify_records(z, head, PLATFORM, archive.stem.split('-')[-1], version=other)
        except ValueError:
            pass
        else:
            raise RuntimeError('incorrect version accepted')
        provenance = json.loads(z.read('provenance.json'))
        predicate = provenance['predicate']['buildDefinition']
        require(predicate['resolvedDependencies'][0]['digest']['gitCommit'] == head, 'wrong source commit')
        require(
            z.read('NOTICE.txt') == notice(version) and (b'No redistribution approval' in notice(version)) == (version == CANDIDATE)
            and z.read('LICENSE.txt') == (ROOT / 'LICENSE').read_bytes(),
            'missing notice',
        )
        sbom = json.loads(z.read('sbom.json'))
        require(
            sbom['metadata']['component']['version']
            == predicate['externalParameters']['candidate' if version == CANDIDATE else 'release']
            == version
            and version.encode() in z.read('NOTICE.txt'),
            'inconsistent candidate version',
        )
        docs = {c['name']: c['hashes'][0]['content'] for c in sbom['components'] if c['type'] == 'file'}
        require(docs == {n: sha256(z.read(n)).hexdigest() for n in RECORDS - {'sbom.json', 'provenance.json'}},
                'unbound archive documents')
        hashes = {
            row['name']: row['hashes'][0]['content']
            for row in sbom['components']
            if row['type'] == 'application'
        }
        require(
            hashes.keys() == executables
            and hashes == {s['name']: s['digest']['sha256'] for s in provenance['subject']},
            'missing subjects',
        )
        for name in sorted(executables):
            content = z.read(name)
            require(
                sha256(content).hexdigest() == hashes[name]
                and z.getinfo(name).external_attr >> 16 == 0o100755,
                'archive changed',
            )
            path = folder / name
            path.write_bytes(content)
            path.chmod(0o700)
    exercise(folder / ('jd2j' + EXE))
    verify_native(folder / ('pluginctl' + EXE))
    for name in ['jd2j', 'pluginctl']:
        subprocess.run(
            [folder / (name + EXE), 'help'],
            cwd=folder,
            env=dict(os.environ, PATH='', JAVA_HOME=''),
            check=True,
            stdout=subprocess.DEVNULL,
            timeout=15,
        )
    subprocess.run(
        [
            'go',
            'test',
            '-v',
            '-count=1',
            '-tags',
            'portable_check',
            './tests/portable',
            '-args',
            '-bin-dir',
            folder,
        ],
        cwd=ROOT,
        check=True,
        timeout=180,
    )
    binaries = {name: folder / (Path(path).name + EXE) for name, path in PROGRAMS.items()}
    with fixture(root, binaries) as runner:
        test_clients(root, runner, binaries)
        env = native_environment(runner)
        data = root / 'production-native'
        data.mkdir(mode=0o700)
        with channel([binaries['daemon'], '-dir', data], data, env) as daemon:
            endpoint = daemon.line()
            with channel([binaries['native'], endpoint], data, env) as peer:
                require(peer.line() == 'ready', 'packaged native window did not start')
                peer.send('{"action":"quit"}')
                try:
                    peer.proc.wait(timeout=1)
                except subprocess.TimeoutExpired:
                    pass
                require(peer.proc.poll() is None and peer.queue.empty(), 'test input enabled in package')
            daemon.send('stop')
            require(daemon.proc.wait(timeout=15) == 0, 'packaged native daemon shutdown')
        print('portable-native visible empty-PATH probe-disabled PASS', flush=True)
    check_updates(binaries)
    return len(sbom['components'])


def measurements(archive):
    with ZipFile(archive) as z:
        inventory = json.loads(z.read('inventory.json'))
        inputs = inventory['inputs']
        members = {name: [z.getinfo(name).file_size, sha256(z.read(name)).hexdigest()] for name in z.namelist()}
        result = dict(members=members, packages=len(inputs['packages']), generated=len(inputs['generated']),
                      embedded=len(inputs['embedded']), present=sum(map(bool, inventory['present'].values())),
                      notices=len(inventory['notices']), modules=len(inputs['modules']),
                      native=sha256(encoded(inventory['native'])).hexdigest())
    if PLATFORM == 'darwin':
        result['sdk'] = subprocess.check_output(['xcrun', '--show-sdk-version'], text=True).strip()
        result['clang'] = subprocess.check_output(['xcrun', 'clang', '--version'], text=True).splitlines()[0]
    return result


def test(root, tag, keep):
    os.chdir(ROOT)
    os.environ.update(CGO_ENABLED='0', GOWORK='off')
    head = checkout(tag)
    version = tag or CANDIDATE
    if keep and (keep.exists() or keep.resolve().is_relative_to(ROOT)):
        raise ValueError('use a new external destination')

    def candidate(label):
        binaries = root / label
        binaries.mkdir(mode=0o700)
        programs, static = build(binaries)
        if label == 'original':
            imports = release_inputs.imports(ROOT, programs, PLATFORM)
            profile = sha256(encoded(dict(static=static, imports=imports))).hexdigest()
            libraries = sorted({Path(lib).name for values in imports.values() for lib in values})
            print('native-inputs', profile, json.dumps(dict(libraries=libraries, **static),
                                                       sort_keys=True, separators=(',', ':')), flush=True)
            if not tag:
                trial, _ = package(programs, root / 'version-test', head, static=static, version='v0.0.0')
                with ZipFile(trial) as z:
                    verify_records(z, head, PLATFORM, trial.stem.split('-')[-1], version='v0.0.0')
        archive, receipt = package(programs, root / (label + '-out'), head, static=static, version=version)
        return programs['pluginctl'], archive, receipt

    verifier, archive, receipt = candidate('original')
    _, repeated, second = candidate('repeat')
    require(receipt.read_bytes() == second.read_bytes(), 'different archive hashes')
    public = sign([receipt])
    cmd = [verifier, 'verify', '-key', public, archive]
    subprocess.run(cmd, check=True, timeout=30)
    signature = receipt.with_name(receipt.name + '.sig')
    original = signature.read_bytes()
    signature.write_bytes(bytes([original[0] ^ 1]) + original[1:])
    require(
        subprocess.run(cmd, timeout=30, capture_output=True).returncode == 1, 'bad test signature accepted'
    )
    signature.write_bytes(original)
    subprocess.run(cmd, check=True, timeout=30)
    tested = files(archive.parent)
    require(set(tested) == {archive.name, receipt.name, signature.name}
            and receipt.read_bytes() == f'{tested[archive.name]}  {archive.name}\n'.encode()
            and signature.stat().st_size == 64, 'inconsistent host test assets')
    approvals = json.loads((ROOT / 'upstream/manifests/redistribution.json').read_bytes())
    try:
        verify(archive.parent, approvals)
    except ValueError:
        pass
    else:
        raise RuntimeError('unreviewed distribution allowed')
    components = unpack(root, archive, head, version)
    audit = measurements(archive)
    size = archive.stat().st_size
    with archive.open('ab') as output:
        output.write(b'x')
    require(subprocess.run(cmd, timeout=30, capture_output=True).returncode == 1, 'tampering accepted')
    rehearsal(root / 'rehearsal', verifier)
    report = dict(name=archive.name, candidate=version, commit=head, bytes=size, components=components,
                  sha256=tested[archive.name], binaries=len(PROGRAMS), audit=audit, test_assets=tested,
                  repeat=True, host_tested=True, denied=True, uploaded=0)
    if keep:
        keep.mkdir(mode=0o700)
        require(sha256(repeated.read_bytes()).hexdigest() == report['sha256'], 'changed repeat')
        shutil.copyfile(repeated, keep / repeated.name)
        shutil.copyfile(second, keep / second.name)
        (keep / (PLATFORM + '.json')).write_bytes(encoded(report))
    print('release-dry-run ' + json.dumps(report, separators=(',', ':')))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--tag')
    parser.add_argument('--keep', type=Path, help='retain the verified unsigned pair and its host report')
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as tmp:
        test(Path(tmp), args.tag, args.keep.absolute() if args.keep else None)
