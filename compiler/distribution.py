"""Only allow a trusted controller to request a detached signature after independent review."""

from base64 import b64encode
from hashlib import sha256
import json
import re

from compiler.driver import invoke
from compiler.lower import Rejected
from compiler.review import select


def request(
    result, runtime, head, approval, builder, *, sequence, issued, expires, rollout, rollback_of=0
):
    if result.get('status') != 'tested':
        raise Rejected('untested_update')
    row = result['record']
    data = result['payloads'][runtime]
    candidate = select(
        None, result['plugin'], runtime, head, row, data, approval, inspector=builder.inspector
    )
    if not candidate:
        raise Rejected('unsigned_update')
    url, expected = row['probe']
    request = dict(
        plugin=candidate.plugin,
        runtime=candidate.runtime,
        sequence=sequence,
        issued=issued,
        expires=expires,
        rollout=rollout,
        rollback_of=rollback_of,
        revision=row['source']['revision'],
        tree=row['source']['tree'],
        head=head,
        pull=approval.pull,
        review=candidate.proof,
        digest=candidate.digest,
        license=row['license_text'],
        input=url,
        expected=expected,
        payload=b64encode(data).decode(),
    )
    # Match encoding/json escaping before the compiler checks canonical bytes.
    text = json.dumps(request, ensure_ascii=False, allow_nan=False, separators=(',', ':'))
    escapes = {ord(c): f'\\u{ord(c):04x}' for c in '<>&\u2028\u2029'}
    return invoke(builder.compiler, text.translate(escapes).encode(), '-package')


def release_id(public, raw):
    """Identifier for a separate release decision, including the key and all delivery conditions."""
    if not isinstance(public, str) or not re.fullmatch(r'[a-f0-9]{64}', public):
        raise Rejected('invalid_signer')
    return sha256(b'JD-2J release decision v1\n' + bytes.fromhex(public) + raw).hexdigest()


def package(result, runtime, head, approval, builder, sign, *, public, permit, **terms):
    raw = request(result, runtime, head, approval, builder, **terms)
    if not isinstance(permit, str) or release_id(public, raw) != permit:
        raise Rejected('unapproved_release')
    signature = sign(public, raw)
    if not isinstance(signature, bytes) or len(signature) != 64:
        raise Rejected('missing_signature')
    signed = signature + raw
    invoke(builder.compiler, signed, '-verify-package', public)
    return signed
