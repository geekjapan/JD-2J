"""Run explicitly reviewed entries. Source-derived data never goes to stdout."""

from base64 import b64encode
from hashlib import sha256
from http.server import HTTPServer
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import threading

import guard
import replay


class FixtureServer(HTTPServer):
    def get_request(self):
        conn, addr = super().get_request()
        conn.settimeout(5)
        return conn, addr

    def handle_error(self, request, client_address):
        self.events.append('handler failure')


def reference(item, case):
    fields = [item['owner'], item['entry'], case['url']]
    fields.extend(
        '-' if arg is None else b64encode(arg.encode()).decode()
        for arg in case['args'] + [None] * (3 - len(case['args']))
    )
    fields.append('registered' if item['registered'] else '')
    if any(set(v) & set('\t\n\r') for v in fields):
        raise ValueError('invalid frame')
    steps = [dict(path='/page', **case['page'])] if case['page'] else []
    with FixtureServer(('127.0.0.1', 0), replay.Replay) as server:
        server.case, server.events, server.responses = dict(job='feature', steps=steps), [], []
        thread = threading.Thread(target=server.serve_forever, args=(0.01,), daemon=True)
        thread.start()
        try:
            record = replay.sidecar('\t'.join(fields), server.server_port, feature=True)
        finally:
            server.shutdown()
            thread.join()
    if server.events != [['GET', '/page', False] for _ in steps]:
        raise ValueError('unexpected request')
    if record.pop('registered', None) != item['registered']:
        raise ValueError('registry mismatch')
    return dict(record, requests=server.events, responses=server.responses)


DIAGNOSTIC = re.compile(
    rb'JD2J_REJECT (?:unresolved (?:input|type|dependency)'
    rb'|semantic mismatch(?:: (?:regex|equality|string concatenation|multiplication|replace needle|replacement|unpaired surrogate))?'
    rb'|unsupported (?:API|assignment|operator|class|property receiver|field|constant(?: qualifier)?|literal'
    rb'|method (?:selection|modifiers)|syntax(?: [A-Z_]+|: uninitialized local|: no method body)?))'
    rb'(?: at [1-9]\d*:[1-9]\d*)?'
)


def save_translation(result, folder):
    errors = [line for line in result.stderr.splitlines() if line.startswith(b'JD2J_REJECT')]
    if result.returncode == 2 and not result.stdout and len(errors) == 1 and DIAGNOSTIC.fullmatch(errors[0]):
        (folder / 'rejected').write_bytes(errors[0])
    elif result.returncode == 0 and result.stdout and not errors:
        (folder / 'method.typed').write_bytes(result.stdout)
    else:
        raise ValueError('converter failure')


def build(item, folder):
    owner, name = item['owner'], item['entry']
    if not re.fullmatch(r'jd\.plugins\.(?:hoster|decrypter)\.[A-Za-z_]\w{0,190}', owner, re.ASCII):
        raise ValueError('class')
    source = Path('/inputs/trunk/src', owner.replace('.', '/') + '.java')
    if sha256(source.read_bytes()).hexdigest() != item['sha256']:
        raise ValueError('source')
    command = [
        'java',
        '-Djd2j.typed=true',
        '-Djd2j.features=true',
        '-cp',
        '/work/classes',
        'Translate',
        str(source),
        os.environ['CLASSPATH'],
        'r54386',
        owner,
        name,
    ]
    result = subprocess.run(command, capture_output=True, timeout=60)
    save_translation(result, folder)


def receipt(item, case, observed):
    fields = [item['owner'], item['sha256'], item['entry'], case, observed]
    data = json.dumps(fields, sort_keys=True, separators=(',', ':')).encode()
    return sha256(data).hexdigest()


def main():
    environment = guard.verify()
    Path('/out/guard.json').write_text(json.dumps(environment, sort_keys=True))
    raw = Path('/study.json').read_bytes()
    if sha256(raw).hexdigest() != os.environ['REVIEW']:
        raise ValueError('changed review')
    doc = replay.read_record(raw)
    for i, item in enumerate(doc['entries']):
        folder = Path('/out', str(i))
        folder.mkdir()
        build(item, folder)
        for j, case in enumerate(item['cases']):
            observed = reference(item, case)
            observed['receipt'] = receipt(item, case, observed)
            (folder / f'{j}.json').write_text(json.dumps(observed, sort_keys=True))


if __name__ == '__main__':
    try:
        main()
    except subprocess.TimeoutExpired:
        sys.exit('lab timeout')
    except Exception:
        sys.exit('lab failure')
