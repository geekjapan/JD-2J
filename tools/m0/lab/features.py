"""Run explicitly reviewed entries. Source-derived data never goes to stdout."""

from base64 import b64encode
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import subprocess
import sys

import guard
import replay


def reference(item, case):
    fields = [item['owner'], item['entry'], case['url']]
    fields.extend(
        '-' if arg is None else b64encode(arg.encode()).decode()
        for arg in case['args'] + [None] * (3 - len(case['args']))
    )
    fields.append(b64encode(item['registered'][0].encode()).decode() if item['registered'] else '')
    if item['entry'] == 'pageCapture':
        fields.extend([item['declaration']['owner'], item['declaration']['entry']])
    if any(set(v) & set('\t\n\r') for v in fields):
        raise ValueError('invalid frame')
    steps = [dict(path='/page', **case['page'])] if case['page'] else []
    with replay.fixture(dict(job='feature', steps=steps)) as server:
        record = replay.sidecar('\t'.join(fields), server.server_port, feature=True)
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


def selection(item):
    return item['position'] + '|' + item['signature']


def save(path, data, hashes):
    if hashes is not None:
        hashes[path.relative_to(Path('/out')).as_posix()] = sha256(data).hexdigest()
    path.write_bytes(data)


def save_translation(result, folder, item=None, hashes=None):
    selected = [line for line in result.stderr.splitlines() if line.startswith(b'JD2J_ENTRY ')]
    if selected != ([('JD2J_ENTRY ' + selection(item)).encode()] if item else []):
        raise ValueError('declaration mismatch')
    errors = [line for line in result.stderr.splitlines() if line.startswith(b'JD2J_REJECT')]
    if result.returncode == 2 and not result.stdout and len(errors) == 1 and DIAGNOSTIC.fullmatch(errors[0]):
        save(folder / 'rejected', errors[0], hashes)
    elif result.returncode == 0 and result.stdout and not errors:
        save(folder / 'method.typed', result.stdout, hashes)
    else:
        raise ValueError('converter failure')


def source_file(item):
    owner = item['owner']
    if not re.fullmatch(r'jd\.plugins\.(?:hoster|decrypter)\.[A-Za-z_]\w{0,190}', owner, re.ASCII):
        raise ValueError('class')
    source = Path('/inputs/trunk/src', owner.replace('.', '/') + '.java')
    if sha256(source.read_bytes()).hexdigest() != item['sha256']:
        raise ValueError('source')
    return source


def build(item, folder, hashes):
    source = source_file(item)
    receiver = []
    if item['entry'] == 'pageCapture':
        receiver = ['-Djd2j.receiver=' + item['owner']]
        item = item['declaration']
        source = source_file(item)
    command = [
        'java',
        *receiver,
        '-Djd2j.typed=true',
        '-Djd2j.features=true',
        *(['-Djd2j.entry=' + selection(item)] if 'signature' in item else []),
        '-cp',
        '/work/classes',
        'Translate',
        str(source),
        os.environ['CLASSPATH'],
        'r54386',
        item['owner'],
        item['entry'],
    ]
    result = subprocess.run(command, capture_output=True, timeout=60)
    save_translation(result, folder, item if 'signature' in item else None, hashes)


def receipt(item, case, observed):
    fields = [item['owner'], item['sha256'], item['entry'], case, observed]
    if 'declaration' in item:
        fields.append(item['declaration'])
    data = json.dumps(fields, sort_keys=True, separators=(',', ':')).encode()
    return sha256(data).hexdigest()


def entry_receipt(item, folder):
    output = 'rejected' if (folder / 'rejected').exists() else 'method.typed'
    return receipt(
        item,
        [item['signature'], item['position']],
        [output, sha256((folder / output).read_bytes()).hexdigest()],
    )


def main():
    environment = guard.verify()
    hashes = {} if 'JD2J_POLICY_RECEIPT' in os.environ else None
    save(Path('/out/guard.json'), json.dumps(environment, sort_keys=True).encode(), hashes)
    raw = Path('/study.json').read_bytes()
    if sha256(raw).hexdigest() != os.environ['REVIEW']:
        raise ValueError('changed review')
    doc = replay.read_record(raw)
    deferred = ('isResumeable', 'getMaxChunks', 'pageCapture')
    mask = os.environ.get('JD2J_POLICY_MASK')
    if mask is not None and (
        doc.get('purpose') != 'isolated-methods' or len(mask) != len(doc['entries'])
        or '1' not in mask or set(mask) - {'0', '1'}
        or any(item['entry'] not in deferred or 'signature' in item for item in doc['entries'])
    ):
        raise ValueError('invalid reference selection')
    for i, item in enumerate(doc['entries']):
        if mask is not None and mask[i] == '0':
            continue
        folder = Path('/out', str(i))
        folder.mkdir()
        if mask is None:
            build(item, folder, hashes)
            if doc.get('purpose') == 'translation-only':
                (folder / 'entry.sha256').write_text(entry_receipt(item, folder), encoding='ascii')
                continue
            if item['entry'] in deferred:
                # Only a second, independently isolated pass may call a successfully compiled method.
                continue
        for j, case in enumerate(item['cases']):
            observed = reference(item, case)
            observed['receipt'] = receipt(item, case, observed)
            save(folder / f'{j}.json', json.dumps(observed, sort_keys=True).encode(), hashes)
    if hashes is not None:
        print(json.dumps(hashes, sort_keys=True))


if __name__ == '__main__':
    try:
        main()
    except subprocess.TimeoutExpired:
        sys.exit('lab timeout')
    except Exception:
        sys.exit('lab failure')
