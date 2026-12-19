"""Only allow a trusted controller to request a detached signature after independent review."""

from base64 import b64encode
import json

from compiler.driver import invoke
from compiler.lower import Rejected
from compiler.review import select


def package(
    result, runtime, head, approval, builder, sign, *, sequence, issued, expires, rollout, rollback_of=0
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
    raw = invoke(builder.compiler, text.translate(escapes).encode(), '-package')
    signature = sign(raw)
    if not isinstance(signature, bytes) or len(signature) != 64:
        raise Rejected('missing_signature')
    return signature + raw
