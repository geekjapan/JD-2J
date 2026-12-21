"""Identify selected source files and embeds from the same Go packages as each binary."""

from hashlib import file_digest, sha256
import json
import os
from pathlib import Path
import re
import shutil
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
        env = dict(build_environment(), GOOS=target, GOARCH=arch, CGO_ENABLED=cgo, GOPROXY='off')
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


def build_environment():
    # Keep package search and linker options out of the ambient Go and C tool configuration.
    options = {'CC', 'CXX', 'LD', 'AR', 'GOFLAGS', 'GOEXPERIMENT', 'GOFIPS140', 'GCC_EXEC_PREFIX',
               'CFLAGS', 'CXXFLAGS', 'CPPFLAGS', 'LDFLAGS', 'CPATH', 'C_INCLUDE_PATH', 'CPLUS_INCLUDE_PATH',
               'OBJC_INCLUDE_PATH', 'LIBRARY_PATH', 'COMPILER_PATH', 'MACOSX_DEPLOYMENT_TARGET',
               'SDKROOT', 'DEVELOPER_DIR', 'GOEXTLINK_ENABLED', 'GOCACHEPROG'}
    for name, value in os.environ.items():
        if value and (name in options or name.startswith(('PKG_CONFIG', 'CGO_')) and name != 'CGO_ENABLED'):
            raise ValueError('unreviewed build setting ' + name)
    return dict(os.environ, GOENV='off', GOWORK='off', GOTOOLCHAIN='local', LC_ALL='C')


def toolchain(target, env):
    def query(*args):
        return subprocess.check_output(args, env=env, text=True, timeout=30).strip()

    def identity(name):
        path = shutil.which(name)
        if not path:
            raise ValueError('missing native tool')
        with open(path, 'rb') as stream:
            return file_digest(stream, 'sha256').hexdigest()

    cc = query('go', 'env', 'CC')
    linker = query(cc, '-print-prog-name=ld')
    if os.name == 'nt' and not linker.lower().endswith('.exe'):
        linker += '.exe'
    tools = dict(compiler=identity(cc), version=query(cc, '--version').splitlines()[0], linker=identity(linker))
    if target == 'darwin':
        tools.update(clang=identity(query('xcrun', '--find', 'clang')), sdk=query('xcrun', '--show-sdk-version'),
                     sdk_build=query('xcrun', '--show-sdk-build-version'))
    if target == 'linux':
        tools.update(gtk=query('pkg-config', '--modversion', 'gtk+-3.0'),
                     webkit=query('pkg-config', '--modversion', 'webkit2gtk-4.1'))
    return tools


def headers(trace, cwd):
    # Go may make the same include absolute or relative depending on the checkout depth.
    names = set()
    for value in set(re.findall(r'^\.+ ([^\r\n]+)\r?$', trace, re.MULTILINE)):
        path = Path(value)
        if not path.is_absolute():
            path = cwd / path
            if not path.is_file():
                # Package-relative headers are in the Go graph. Temporary cgo glue is already gone.
                continue
        names.add(path.resolve(strict=True))
    if not names:
        raise ValueError('missing compiler header trace')
    rows = sorted((p.name, sha256(p.read_bytes()).hexdigest()) for p in names)
    return dict(files=len(rows), sha256=sha256(json.dumps(rows).encode()).hexdigest())


def link_inputs(trace, cwd):
    """Record static inputs read by the system linker, outside Go's generated object directory."""
    objects = {}
    compiler, separator, linker = trace.rpartition('host link: ')
    if not separator:
        raise ValueError('missing linker trace')
    for line in linker.splitlines()[1:]:
        path = line.strip().replace('\\', '/')
        if not re.match(r'^(?:[A-Za-z]:)?/', path):
            continue
        if re.search(r'/go-link-\d+/(?:go\.o|\d+\.o|export_file\.def)$', path):
            continue
        if re.search(r'(?:\.tbd|\.so(?:\.\d+)*)$', path):
            continue
        source = Path(re.sub(r'(?<=\.a)\([^()]+\)$', '', path))
        if not re.fullmatch(r'[\w.+-]+\.(a|o)', source.name) or not source.is_file():
            raise ValueError('unknown linker input')
        objects[source] = source.name
    result = {name: sha256(path.read_bytes()).hexdigest() for path, name in objects.items()}
    if not result or len(result) != len(objects):
        raise ValueError('missing or ambiguous linker input')
    return dict(objects=result, headers=headers(compiler, cwd))


def imports(root, binaries, target):
    return json.loads(subprocess.check_output(
        ['go', 'run', '-trimpath', '-mod=readonly', './tools/imports', target, *binaries.values()],
        cwd=root, env=dict(build_environment(), CGO_ENABLED='0', GOPROXY='off'), timeout=120,
    ))
