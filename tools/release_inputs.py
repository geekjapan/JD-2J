"""Identify selected source files and embeds from the same Go packages as each binary."""

from hashlib import sha256
import json
import os
from pathlib import Path
import re
import subprocess

SOURCES = ('GoFiles', 'CgoFiles', 'CFiles', 'CXXFiles', 'MFiles', 'HFiles', 'FFiles', 'SFiles',
           'SwigFiles', 'SwigCXXFiles', 'SysoFiles', 'EmbedFiles')
FIELDS = ('ImportPath', 'Dir', 'Module', 'Standard', *SOURCES)


def packages(root, args, env):
    raw = subprocess.check_output(
        ['go', 'list', '-mod=readonly', '-deps', '-json=' + ','.join(FIELDS), *args],
        cwd=root, env=env, timeout=120,
    ).decode()
    decoder = json.JSONDecoder()
    offset = 0
    while offset < len(raw):
        row, offset = decoder.raw_decode(raw, offset)
        while offset < len(raw) and raw[offset].isspace():
            offset += 1
        yield row


def selected(root, project, builds, target, arch):
    packages_by_program, inputs, generated, embedded, modules = {}, {}, {}, {}, {}
    origins, assets = {}, {}
    for program, (directory, args, cgo) in builds.items():
        env = dict(os.environ, GOWORK='off', GOOS=target, GOARCH=arch, CGO_ENABLED=cgo, GOPROXY='off')
        names = []
        for row in packages(directory, args, env):
            pkg, folder = row['ImportPath'], Path(row['Dir'])
            module = row.get('Module', {})
            if row.get('Standard'):
                origin = 'Go'
            elif module.get('Path') in (project, project + '/frontend/desktop'):
                if not folder.resolve().is_relative_to(root):
                    raise ValueError('unexpected project input')
                origin = 'JD-2J'
            else:
                name, version = module['Path'], module['Version']
                if 'Replace' in module or modules.setdefault(name, version) != version:
                    raise ValueError('unexpected source module')
                origin = name + '@' + version
            names.append(pkg)
            if origins.setdefault(pkg, origin) != origin:
                raise ValueError('conflicting input origin')
            files = inputs.setdefault(pkg, {})
            for field in SOURCES:
                for name in row.get(field, []):
                    file = folder / name
                    if file.is_symlink() or not file.resolve().is_relative_to(folder.resolve()):
                        raise ValueError('indirect source file')
                    data = file.read_bytes()
                    digest = sha256(data).hexdigest()
                    if files.setdefault(name, digest) != digest:
                        raise ValueError('conflicting source file')
                    key = pkg + '/' + name
                    if field == 'EmbedFiles':
                        embedded[key] = digest
                        assets[key] = data
                    elif re.search(rb'(?im)^// (?:Code generated|.*DO NOT EDIT\.)', data[:4096]):
                        generated[key] = digest
        packages_by_program[program] = sorted(names)
    files = {k: dict(origin=origins[k], files=len(v),
                     sha256=sha256(json.dumps(v, sort_keys=True).encode()).hexdigest()) for k, v in inputs.items()}
    return dict(os=target, arch=arch, packages=files, programs=packages_by_program, modules=modules,
                generated=generated, embedded=embedded), assets
