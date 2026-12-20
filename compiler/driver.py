"""Build once, then validate and run offline documents over bounded pipes."""

import json
import os
import re
import subprocess
from base64 import b64decode
from pathlib import Path

from compiler.lower import Rejected

ROOT = Path(__file__).resolve().parents[1]


def build(directory):
    env = dict(os.environ, CGO_ENABLED='0', GOWORK='off')
    programs = []
    for name in ('compiler', 'compat'):
        exe = directory / (name + ('.exe' if os.name == 'nt' else ''))
        subprocess.run(
            ['go', 'build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-o', str(exe), './cmd/' + name],
            cwd=ROOT,
            env=env,
            check=True,
            timeout=300,
        )
        programs.append(exe)
    return programs


def invoke(exe, payload, *options):
    data = (
        payload
        if isinstance(payload, bytes)
        else json.dumps(payload, ensure_ascii=False, separators=(',', ':')).encode()
    )
    if len(data) > 2 << 20:
        raise Rejected('limit')
    try:
        result = subprocess.run([str(exe), *options], input=data, capture_output=True, timeout=15)
    except subprocess.TimeoutExpired as error:
        if options == ('-feature',) and error.stdout:
            raise Rejected('runtime_unsafe_result') from None
        raise
    if result.returncode:
        if options == ('-feature',) and result.stdout:
            raise Rejected('runtime_unsafe_result')
        match = re.fullmatch(rb'(?:(\d+:\d+) )?([a-z_]+)\s*', result.stderr)
        if result.returncode == 1 and not result.stdout and match:
            raise Rejected(match[2].decode(), match[1].decode() if match[1] else None)
        raise Rejected('backend_failure')
    return result.stdout


def generate(exe, program):
    data = invoke(exe, program)
    if data != invoke(exe, program):
        raise Rejected('nondeterministic')
    result = json.loads(data)
    raw = b64decode(result['ir'], validate=True)
    dsl = b64decode(result['dsl'], validate=True)
    if json.loads(raw) != json.loads(dsl) or json.loads(raw)['manifest'] != program['manifest']:
        raise Rejected('manifest_mismatch')
    return raw, dsl, result['folds']


def wasm(exe, raw):
    module = invoke(exe, raw, '-wasm')
    if not module.startswith(b'\0asm') or module != invoke(exe, raw, '-wasm'):
        raise Rejected('nondeterministic')
    return module


def diagnose(stderr):
    # Return only the compiler's category and position, never source snippets or host paths.
    match = re.search(rb'(?m)^JD2J_REJECT ([^\r\n]+)\r?$', stderr)
    if not match:
        return Rejected('manual_review')
    message = match[1].decode(errors='replace')
    position = re.search(r' at ([1-9]\d*:[1-9]\d*)', message)
    for token, reason in (
        ('unresolved', 'unresolved_dependency'),
        ('semantic mismatch', 'semantic_mismatch'),
        ('unsupported API', 'unsupported_api'),
        ('unsupported', 'unsupported_syntax'),
    ):
        if token in message:
            return Rejected(reason, position[1] if position else None)
    return Rejected('manual_review', position[1] if position else None)
