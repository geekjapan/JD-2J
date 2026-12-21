"""Launch a bounded, offline experiment on a local Linux Docker engine."""

import argparse
import json
import os
import re
import subprocess
import uuid
from pathlib import Path

from tools.m0.mirror import files, tree_digest

ROOT = Path(__file__).resolve().parents[2]
LAB = ROOT / 'tools/m0/lab'
IMAGE = 'sha256:876a66d9f2faa8a058c2b081140301ae92d609de59faf50ff276df5468d54433'
RUNTIME = '423a8cc9442c2537248080f32647ae66f8036910be9cc28d34508790abb12cb9'


def check_sources(cache):
    pins = json.loads((ROOT / 'upstream/manifests/snapshots.json').read_text())
    inputs = cache / 'full'
    if inputs.is_symlink() or {p.name for p in inputs.iterdir()} != pins.keys():
        raise ValueError('unexpected input mount')
    for project, pin in pins.items():
        source = cache / 'full' / project
        entries = files(source)
        fingerprint = tree_digest(entries)
        if fingerprint != pin['sha256']:
            raise ValueError(f'{project}: changed build inputs')


def check_runtime(cache, approved_digest):
    build = cache / 'runtime'
    hashes = files(build)
    if (
        hashes != json.loads((cache / 'runtime-hashes.json').read_bytes())
        or tree_digest(hashes) != approved_digest
    ):
        raise ValueError('build differs from approved runtime')
    return build


def launch(
    cache, job, out, approved_image=IMAGE, approved_runtime=RUNTIME, *,
    candidate=None, mapper=None, study=None, entry_owners=None, policy_mask=None,
):
    if os.name != 'posix' or os.getuid() == 0 or os.environ.get('DOCKER_HOST'):
        raise RuntimeError('requires a local Docker context and an unprivileged user')
    endpoint = subprocess.check_output(
        ['docker', 'context', 'inspect', '--format', '{{.Endpoints.docker.Host}}'], text=True
    ).strip()
    if not endpoint.startswith('unix://'):
        raise RuntimeError('refusing remote Docker daemon')
    if cache.is_relative_to(ROOT) or out.parent != cache or cache.stat().st_mode & 0o077:
        raise ValueError('use a private cache outside the checkout')
    if any(c in str(path) for path in (cache, out, LAB) for c in ',\n\r"'):
        raise ValueError('ambiguous Docker mount')
    image = (cache / 'jdk.iid').read_text().strip()
    if image != approved_image or not re.fullmatch(r'sha256:[0-9a-f]{64}', image):
        raise ValueError('local image differs from approved image')
    check_sources(cache)
    name = 'jd2j-m0-' + uuid.uuid4().hex
    command = [
        'docker',
        'run',
        '--rm',
        '--init',
        '--name',
        name,
        '--pull=never',
        '--entrypoint=/usr/bin/timeout',
        '--network=none',
        '--read-only',
        '--cap-drop=ALL',
        '--security-opt=no-new-privileges',
        '--user',
        f'{os.getuid()}:{os.getgid()}',
        '--pids-limit=512',
        '--memory=5g',
        '--memory-swap=5g',
        '--cpus=4',
        '--tmpfs',
        '/tmp:rw,noexec,nosuid,size=256m,mode=1777',
        '--tmpfs',
        '/work:rw,nosuid,size=1g,mode=1777',
        '-e',
        'HOME=/work',
        '--mount',
        f'type=bind,src={LAB},dst=/lab,readonly',
        '--mount',
        f'type=bind,src={cache}/full,dst=/inputs,readonly',
        '--mount',
        f'type=bind,src={out},dst=/out',
    ]
    if job == 'build':
        if out != cache / 'runtime':
            raise ValueError('expected runtime directory')
        expanded = cache / 'checkouts/trunk/src'
        digest = (ROOT / 'upstream/manifests/trunk-src-expanded.sha256').read_text().strip()
        if expanded.resolve() != expanded or tree_digest(files(expanded)) != digest:
            raise ValueError('changed SVN keyword expansion')
        command.extend(['--mount', f'type=bind,src={expanded},dst=/inputs/trunk/src,readonly'])
    else:
        build = check_runtime(cache, approved_runtime)
        command.extend(['--mount', f'type=bind,src={build},dst=/build,readonly'])
    if job in ('impact','crawler'):
        if candidate is None:
            candidate = (
                cache / 'full/trunk',
                json.loads((ROOT / 'upstream/manifests/snapshots.json').read_bytes())['trunk']['sha256'],
            )
        source, expected = candidate
        if (
            source.resolve() != source
            or source.is_relative_to(ROOT)
            or any(c in str(source) for c in ',\n\r"')
            or tree_digest(files(source)) != expected
        ):
            raise ValueError('unverified analysis input')
        command.extend(['--mount', f'type=bind,src={source},dst=/analysis,readonly'])
    if job == 'crawler':
        owner, revision = mapper
        if (not re.fullmatch(r'jd\.plugins\.decrypter\.[A-Za-z_][A-Za-z_0-9]{0,200}',owner)
                or type(revision) is not int or not 1 <= revision <= 999999999):
            raise ValueError('invalid crawler entry')
        command.extend(['-e', 'MAPPER=' + owner, '-e', f'REVISION=r{revision}'])
    policy = False
    if policy_mask is not None and job != 'features':
        raise ValueError('invalid reference job')
    if job == 'features':
        if not study or len(study)!=2:
            raise ValueError('missing review')
        path,expected = study
        accepted = json.loads((ROOT / 'docs/verification/data/studies.json').read_bytes())
        if (expected not in accepted.values() or path.parent != cache or path.resolve() != path or not path.is_file()
                or path.stat().st_mode & 0o077 or path.stat().st_nlink != 1
                or path.stat().st_uid != os.getuid() or any(c in path.name for c in ',\n\r"')
                or not re.fullmatch(r'[0-9a-f]{64}',expected)):
            raise ValueError('invalid review')
        command.extend(['--mount',f'type=bind,src={path},dst=/study.json,readonly','-e','REVIEW='+expected])
        policy = expected in (accepted['resume-policy'], accepted['chunk-policy'], accepted['inherited-capture'])
        if policy:
            command.extend(['-e', 'JD2J_POLICY_RECEIPT=1'])
        if policy_mask is not None:
            if (not policy
                    or not re.fullmatch('[01]{1,1782}', policy_mask) or '1' not in policy_mask):
                raise ValueError('invalid reference selection')
            command.extend(['-e', 'JD2J_POLICY_MASK=' + policy_mask])
    if job == 'diff':
        receipt = ROOT / 'docs/verification/data/comparison.json'
        command.extend(['--mount', f'type=bind,src={receipt},dst=/expected.json,readonly'])
    if job == 'entries' and (not entry_owners or len(entry_owners) > 1782
            or entry_owners != sorted(set(entry_owners))
            or not all(re.fullmatch(r'jd\.plugins\.(?:hoster|decrypter)\.[A-Za-z_]\w{0,190}', owner, re.ASCII)
                       for owner in entry_owners)):
        raise ValueError('invalid entry owners')
    out.mkdir(mode=0o700)
    if job == 'entries':
        (out / 'owners.txt').write_bytes(('\n'.join(entry_owners) + '\n').encode('ascii'))
    command += [
        image,
        '-k',
        '5',
        '900',
        'sh',
        '-ec',
        'python3 /lab/guard.py && exec sh /lab/"$1".sh',
        'lab',
        job,
    ]
    try:
        result = subprocess.run(command, check=True, timeout=930, stdout=subprocess.PIPE if policy else None)
        if policy:
            guard, manifest = result.stdout.splitlines()
            hashes = files(out)
            if (guard != (out / 'guard.json').read_bytes()
                    or manifest != json.dumps(hashes, sort_keys=True).encode()):
                raise ValueError('changed policy output')
            return hashes
        if job == 'build':
            hashes = files(out)
            with (cache / 'runtime-hashes.json').open('x') as f:
                json.dump(hashes, f, sort_keys=True)
            print('Runtime tree SHA-256 for separate review:', tree_digest(hashes))
    finally:
        active = subprocess.check_output(['docker', 'ps', '-q', '--filter', f'name=^/{name}$'], text=True)
        if active.strip():
            subprocess.run(['docker', 'kill', name], check=True)
            raise RuntimeError('lab did not terminate normally')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('cache', type=Path)
    parser.add_argument(
        'job', choices=['build', 'registry', 'analyze', 'baseline', 'bridge', 'translate', 'diff', 'impact']
    )
    parser.add_argument('output', type=Path)
    parser.add_argument('--image-id', default=IMAGE, help='explicitly reviewed local image ID')
    parser.add_argument(
        '--runtime-sha256', default=RUNTIME, help='separately reviewed full runtime tree hash'
    )
    args = parser.parse_args()
    launch(args.cache.resolve(), args.job, args.output.resolve(), args.image_id, args.runtime_sha256)
