"""Import an independently compared SVN snapshot into a private, local bare Git store."""

import argparse
import hashlib
import json
import os
import subprocess
import tempfile
import uuid
import xml.etree.ElementTree as ET
from pathlib import Path


def files(root):
    if root.is_symlink() or not root.is_dir():
        raise ValueError('expected a source directory')
    result = {}
    for p in sorted(root.rglob('*')):
        name = p.relative_to(root).as_posix()
        if p.is_symlink() or '.git' in name.lower().split('/') or any(c in name for c in '\r\n\t'):
            raise ValueError(f'unsafe source path: {name!r}')
        if p.is_dir():
            continue
        if not p.is_file():
            raise ValueError('non-regular source file')
        with p.open('rb') as f:
            result[name] = hashlib.file_digest(f, 'sha256').hexdigest()
    if not result:
        raise ValueError('no source files')
    return result


def tree_digest(manifest):
    return hashlib.sha256(''.join(f'{manifest[n]}  {n}\n' for n in sorted(manifest)).encode()).hexdigest()


def versions(cache, project, pin):
    listings = cache / 'lists'
    local = ET.parse(listings / f'{project}-wc.xml')
    # Older inventories recorded absolute checkout paths. New ones survive the atomic rename.
    source = Path('.') if local.find('entry').get('path') == '.' else cache / 'checkouts' / project
    remote = ET.parse(listings / f'{project}.xml')
    if remote.find('list').get('path') != pin['url'] or local.findtext('entry/url') != pin['url']:
        raise ValueError('SVN metadata refers to a different path')
    if ET.parse(listings / f'{project}-local-externals.xml').findall('.//property'):
        raise ValueError('unexpected svn:externals')
    result = {}
    for entry in local.findall('entry[@kind="file"]'):
        name = Path(entry.get('path')).relative_to(source).as_posix()
        if (
            name in result
            or entry.findtext('repository/uuid') != pin['uuid']
            or int(entry.get('revision')) != pin['revision']
        ):
            raise ValueError('mixed or duplicate checkout metadata')
        result[name] = int(entry.find('commit').get('revision'))
    expected = {
        e.findtext('name'): int(e.find('commit').get('revision'))
        for e in remote.findall('.//entry[@kind="file"]')
    }
    if expected != result or len(result) != pin['files']:
        raise ValueError('unexpected SVN version metadata')
    return result


def mirror(source, replica, dest, url, repository, revision, expected=None):
    repository = str(uuid.UUID(repository))
    if revision < 1 or not url.startswith('svn://') or any(c in url for c in '\r\n\t@'):
        raise ValueError('invalid SVN coordinates')
    if source.resolve() == replica.resolve():
        raise ValueError('an independent export is required')
    if dest.resolve().is_relative_to(Path(__file__).resolve().parents[2]):
        raise ValueError('keep the mirror outside the development repository')
    manifest = files(source)
    if manifest != files(replica):
        raise ValueError('replica differs')
    fingerprint = tree_digest(manifest)
    if expected and fingerprint != expected:
        raise ValueError('unexpected snapshot digest')
    key = hashlib.sha256(url.encode()).hexdigest()[:16]
    ref = f'refs/svn/{repository}/{key}/{revision}'
    env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}
    env.update(
        GIT_CONFIG_GLOBAL=os.devnull,
        GIT_CONFIG_NOSYSTEM='1',
        GIT_AUTHOR_NAME='SVN snapshot',
        GIT_AUTHOR_EMAIL='svn@invalid.example',
        GIT_COMMITTER_NAME='SVN snapshot',
        GIT_COMMITTER_EMAIL='svn@invalid.example',
        GIT_AUTHOR_DATE='2000-01-01T00:00:00Z',
        GIT_COMMITTER_DATE='2000-01-01T00:00:00Z',
    )
    if not dest.exists():
        subprocess.run(['git', 'init', '--bare', '--quiet', '--template=', str(dest)], env=env, check=True)
    if dest.is_symlink() or not (dest / 'HEAD').is_file():
        raise ValueError('expected private bare mirror')

    def git(*args, data=None):
        return (
            subprocess.run(
                ['git', '-c', 'core.hooksPath=' + os.devnull, '--git-dir=' + str(dest), *args],
                input=data,
                env=env,
                stdout=subprocess.PIPE,
                check=True,
            )
            .stdout.decode()
            .strip()
        )

    if git('rev-parse', '--is-bare-repository') != 'true' or git('remote'):
        raise ValueError('only a local bare mirror without remotes is accepted')
    names = sorted(manifest)
    with tempfile.TemporaryDirectory() as tmp:
        env['GIT_INDEX_FILE'] = str(Path(tmp) / 'index')
        objects = git(
            'hash-object',
            '-w',
            '--no-filters',
            '--stdin-paths',
            data=''.join(f'{(source / n).absolute().as_posix()}\n' for n in names).encode(),
        ).splitlines()
        rows = ''.join(f'100644 {oid}\t{name}\0' for name, oid in zip(names, objects, strict=True))
        git('update-index', '-z', '--index-info', data=rows.encode())
        tree = git('write-tree')
    if manifest != files(source):
        raise ValueError('source changed during import')
    message = f'{url}@{revision}\nUUID {repository}\nSHA256 {fingerprint}\n'
    commit = git('commit-tree', tree, data=message.encode())
    existing = git('for-each-ref', '--format=%(objectname)', ref)
    if existing and existing != commit:
        raise ValueError('refusing to replace an existing revision')
    if not existing:
        git('update-ref', ref, commit, '0' * len(commit))
    if git('rev-parse', ref) != commit:
        raise ValueError('lost ref update')
    return dict(
        url=url, uuid=repository, revision=revision, files=len(names), sha256=fingerprint, git=commit, ref=ref
    )


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('cache', type=Path)
    parser.add_argument('--pins', type=Path)
    args = parser.parse_args()
    cache = args.cache.resolve()
    pins = json.loads(args.pins.read_text()) if args.pins else None
    output = {}
    for project in ('trunk', 'browser', 'MyJDownloaderClient', 'utils'):
        entry = ET.parse(cache / f'{project}.xml').find('entry')
        url, repo, revision = entry.findtext('url'), entry.findtext('repository/uuid'), int(entry.get('revision'))
        if pins and (url, repo, revision) != tuple(pins[project][k] for k in ('url', 'uuid', 'revision')):
            raise ValueError('coordinates differ from pinned snapshot')
        source = cache / 'full' / project
        listing = ET.parse(cache / 'lists' / f'{project}.xml').findall('.//entry[@kind="file"]')
        if {x.findtext('name') for x in listing} != {
            p.relative_to(source).as_posix() for p in source.rglob('*') if p.is_file()
        }:
            raise ValueError(f'{project}: incomplete export')
        if ET.parse(cache / 'lists' / f'{project}-local-externals.xml').findall('.//property'):
            raise ValueError(f'{project}: review externals before importing')
        output[project] = mirror(
            source,
            cache / 'replica' / project,
            cache / 'mirror.git',
            url,
            repo,
            revision,
            pins[project]['sha256'] if pins else None,
        )
    if pins is not None and pins != output:
        raise ValueError('mirror receipt changed')
    print(json.dumps(output, indent=2, sort_keys=True))
