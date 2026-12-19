"""Exercise real local archive bytes and an isolated, synthetic three-platform release rehearsal."""

from base64 import b64decode, b64encode
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from zipfile import ZipFile, ZipInfo

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from interface import channel, eventually, measure, processes, terminate
from tools.distribution import (
    EXE,
    PROGRAMS,
    ROOT,
    PLATFORM,
    NOTICE,
    build,
    draft,
    encoded,
    package,
    records,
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


def rehearsal(folder, verifier, head):
    folder.mkdir()

    def samples(other, notice='JD-2J contributors. Synthetic data only.', omit=None):
        checks = []
        for platform in ('darwin', 'windows', 'linux'):
            item = folder / f'jd2j-{platform}-amd64.zip'
            source = other if platform == 'windows' else head
            suffix = '.exe' if platform == 'windows' else ''
            names = sorted(Path(p).name + suffix for p in PROGRAMS.values())
            body = b'no program, synthetic local check'
            digest = sha256(body).hexdigest()
            mock = records(
                source,
                dict.fromkeys(names, digest),
                'go1.26.12',
                {('test.example/sample', 'v1.0.0'): 'h1:' + b64encode(sha256(body).digest()).decode()},
                platform,
                'amd64',
            )
            bom = json.loads(mock['sbom.json'])
            proof = json.loads(mock['provenance.json'])
            meta = proof['predicate']['buildDefinition']
            if omit in ('framework', 'library'):
                bom['components'] = [c for c in bom['components'] if c['type'] != omit]
            elif omit == 'runDetails':
                del proof['predicate'][omit]
            elif omit == 'buildType':
                del meta[omit]
            with ZipFile(item, 'w') as z:
                entries = {
                    'NOTICE.txt': notice.encode(),
                    'provenance.json': encoded(proof),
                    'sbom.json': encoded(bom),
                }
                for name, data in (entries | dict.fromkeys(names, body)).items():
                    entry = ZipInfo(name)
                    entry.create_system = 3
                    entry.external_attr = (0o100755 if name in names else 0o100644) << 16
                    z.writestr(entry, data)
            receipt = item.with_name(item.name + '.sha256')
            receipt.write_bytes((sha256(item.read_bytes()).hexdigest() + '  ' + item.name + '\n').encode())
            checks.append(receipt)
        return sign(checks)

    def review(key):
        # Only inert synthetic files are approved here.
        rows = {
            name: dict(sha256=digest, review_commit=head, license='LicenseRef-Project', decision='ALLOW')
            for name, digest in files(folder).items()
        }
        raw = encoded(dict(tag='v0.0.0', head=head, key=key, files=rows))
        reviewer, sigs = signatures([b'JD-2J review v1\n' + raw])
        return reviewer, sigs[0] + raw

    def simulate(key, record, tag='v0.0.0'):
        reviewer, signed = record
        return draft(folder, signed, tag, head, verifier=verifier, public=key, reviewer=reviewer)

    def rejects(*args):
        try:
            simulate(*args)
        except (ValueError, subprocess.CalledProcessError):
            return
        raise RuntimeError('bad candidate accepted')

    mixed = samples('0' * 40)
    rejects(mixed, review(mixed))
    restricted = samples(head, NOTICE)
    rejects(restricted, review(restricted))
    for field in ['framework', 'library', 'runDetails', 'buildType']:
        incomplete = samples(head, omit=field)
        rejects(incomplete, review(incomplete))
    key = samples(head)
    record = review(key)
    cmd = simulate(key, record)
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


def unpack(root, archive, head):
    folder = root / 'extracted'
    folder.mkdir(mode=0o700)
    executables = {Path(p).name + EXE for p in PROGRAMS.values()}
    with ZipFile(archive) as z:
        require(
            sorted(z.namelist()) == sorted(executables | {'sbom.json', 'provenance.json', 'NOTICE.txt'}),
            'unknown archive member',
        )
        verify_records(z, head, PLATFORM, archive.stem.split('-')[-1], executables)
        provenance = json.loads(z.read('provenance.json'))
        predicate = provenance['predicate']['buildDefinition']
        require(predicate['resolvedDependencies'][0]['digest']['gitCommit'] == head, 'wrong source commit')
        require(b'No redistribution approval' in z.read('NOTICE.txt'), 'missing notice')
        sbom = json.loads(z.read('sbom.json'))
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
    for name in ['jd2j', 'pluginctl']:
        subprocess.run(
            [folder / (name + EXE), 'help'],
            cwd=folder,
            env=dict(os.environ, PATH='', JAVA_HOME=''),
            check=True,
            stdout=subprocess.DEVNULL,
            timeout=15,
        )
    profile = root / 'smoke'
    profile.mkdir(mode=0o700)
    env = dict(
        os.environ,
        WEBVIEW2_USER_DATA_FOLDER=str(profile / 'webview'),
        XDG_DATA_HOME=str(profile / 'data'),
        XDG_CACHE_HOME=str(profile / 'cache'),
    )
    before = processes()
    with channel([folder / ('daemon' + EXE), '-dir', profile], folder, env) as daemon:
        endpoint = daemon.line()
        require(endpoint.startswith('http://127.0.0.1:'), 'daemon did not start')
        window = subprocess.Popen([folder / ('desktop' + EXE), endpoint], cwd=folder, env=env)
        try:

            def running():
                require(window.poll() is None and daemon.proc.poll() is None, 'packaged process stopped')
                try:
                    return measure(before, daemon.proc.pid, window.pid)['helper_count'] > 0
                except RuntimeError:
                    return False

            eventually(running, 'packaged WebView did not launch', 45)
        finally:
            terminate(window)
        daemon.send('stop')
        require(daemon.proc.wait(20) == 0, 'shutdown failed')
    return len(sbom['components'])


def test(root):
    os.chdir(ROOT)
    os.environ.update(CGO_ENABLED='0', GOWORK='off')
    head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()

    def candidate(label):
        binaries = root / label
        binaries.mkdir(mode=0o700)
        programs = build(binaries)
        archive, receipt = package(programs, root / (label + '-out'), head)
        return programs['pluginctl'], archive, receipt

    verifier, archive, receipt = candidate('original')
    _, _, second = candidate('repeat')
    require(receipt.read_bytes() == second.read_bytes(), 'different archive hashes')
    public = sign([receipt])
    cmd = [verifier, 'verify', '-key', public, archive]
    subprocess.run(cmd, check=True, timeout=30)
    approvals = json.loads((ROOT / 'upstream/manifests/redistribution.json').read_bytes())
    try:
        verify(archive.parent, approvals)
    except ValueError:
        pass
    else:
        raise RuntimeError('unreviewed distribution allowed')
    components = unpack(root, archive, head)
    size = archive.stat().st_size
    with archive.open('ab') as output:
        output.write(b'x')
    require(subprocess.run(cmd, timeout=30, capture_output=True).returncode == 1, 'tampering accepted')
    rehearsal(root / 'rehearsal', verifier, head)
    print(
        'release-dry-run '
        + json.dumps(
            dict(
                name=archive.name,
                commit=head,
                bytes=size,
                components=components,
                sha256=receipt.read_text().split()[0],
                binaries=len(PROGRAMS),
                repeat=True,
                denied=True,
                uploaded=0,
            ),
            separators=(',', ':'),
        )
    )


if __name__ == '__main__':
    with tempfile.TemporaryDirectory() as tmp:
        test(Path(tmp))
