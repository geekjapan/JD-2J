"""Build draft repair requests and select a release candidate inside the trusted controller."""

from dataclasses import dataclass
from hashlib import sha256
import json
import re
import subprocess

from compiler.driver import invoke
from compiler.lower import Rejected


def propose(variant, head, authorized_refs, create):
    # Ref approvals belong to the operator. Nothing from the failed sample enters the PR.
    failure = 'refused' if variant.get('translation') == 'refused' else variant.get('status')
    if failure not in ('refused', 'different', 'unsupported') or not re.fullmatch('[0-9a-f]{40}', head):
        raise Rejected('invalid_repair')
    branch = 'repair/' + head[:12]
    if authorized_refs.get(branch) != head:
        raise Rejected('unapproved_branch')
    request = dict(
        repository_full_name='geekjapan/JD-2J',
        base='main',
        head=branch,
        draft=True,
        title='fix(compiler): review proposed compatibility repair',
        body=f'The comparison reported {failure}. The approved branch points to {head}. '
        'Require a fresh differential comparison, independent review and checks on all three platforms. '
        'This draft grants no publishing permission.',
    )
    return create(**request)


@dataclass(frozen=True)
class Candidate:
    plugin: str
    runtime: str
    version: tuple[int, int, int]
    digest: str
    proof: str


@dataclass(frozen=True)
class Approval:
    # Supplied by the release controller, never loaded from the candidate.
    proof: str
    pull: int
    author: str
    reviewer: str
    tested: frozenset[str]
    required: frozenset[str]
    rights: str
    merged: bool


def fingerprint(plugin, runtime, head, row, payload):
    if not isinstance(payload, bytes) or not payload:
        raise Rejected('missing_payload')
    data = dict(
        plugin=plugin,
        runtime=runtime,
        head=head,
        record=row,
        payload=sha256(payload).hexdigest(),
    )
    return sha256(
        json.dumps(data, sort_keys=True, separators=(',', ':'), allow_nan=False).encode()
    ).hexdigest()


def select(current, plugin, runtime, head, row, payload, approval, *, inspector):
    """Return the last known good candidate unchanged on any incomplete update."""
    try:
        if (
            not isinstance(approval, Approval)
            or approval.merged is not True
            or type(approval.pull) is not int
            or approval.pull <= 0
            or not approval.author
            or not approval.reviewer
            or approval.author.casefold() == approval.reviewer.casefold()
            or approval.tested != {'windows', 'macos', 'linux'}
            or not approval.required
            or approval.rights != 'ALLOW'
            or row['redistribution'] != 'ALLOW'
            or row['full_class'] != 'verified'
            or row['gaps']
            or not re.fullmatch('[a-z][a-z0-9-]{0,62}', plugin)
            or runtime not in ('dsl', 'wasm')
            or not re.fullmatch('[0-9a-f]{40}', head)
            or not re.fullmatch('[0-9a-f]{64}', row['source']['sha256'])
            or type(row['source']['revision']) is not int
            or row['source']['revision'] <= 0
        ):
            return current
        cases = row['scope']['cases']
        variant = row['variants'][runtime]
        artifact = variant['artifact']
        if (
            not isinstance(cases, list)
            or sorted(cases) != sorted(approval.required)
            or variant['cases'].keys() != approval.required
            or any(c != {'status': 'equal', 'differences': []} for c in variant['cases'].values())
            or variant['status'] != 'equal'
            or variant['translation'] != 'generated'
            or variant['intervention'] != 'none'
            or variant['refusal'] is not None
            or artifact['api'] != '1.0'
            or not re.fullmatch(
                r'(?:0|[1-9][0-9]{0,8})(?:\.(?:0|[1-9][0-9]{0,8})){2}',
                artifact['version'],
            )
        ):
            return current
        proof = fingerprint(plugin, runtime, head, row, payload)
        digest = sha256(payload).hexdigest()
        if proof != approval.proof or artifact['hashes'][runtime] != digest:
            return current
        version = tuple(map(int, artifact['version'].split('.')))
        if current and ((current.plugin, current.runtime) != (plugin, runtime) or version <= current.version):
            return current
        # Only the normal runtime may attest to the bytes. Observation-only IR cannot be installed.
        if not inspector or not inspector.is_absolute():
            return current
        manifest = json.loads(invoke(inspector, payload, '-check-' + runtime))
        source = manifest['source']
        revision = str(row['source']['revision'])
        if (
            manifest != artifact['manifest']
            or manifest['id'] != plugin
            or manifest['runtime'] != runtime
            or manifest['api'] != artifact['api']
            or manifest['version'] != artifact['version']
            or manifest['methods'] != [row['scope']['feature']]
            or source['sha256'] != row['source']['sha256']
            or source['revision'] not in (revision, 'r' + revision)
        ):
            return current
        return Candidate(plugin, runtime, version, digest, proof)
    except (AttributeError, KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError):
        return current


def intervention(updates):
    """One outcome per upstream update, independent of the number of variants."""
    if any(v not in ('manual', 'automatic', 'unknown') for v in updates.values()):
        raise Rejected('invalid_updates')
    values = list(updates.values())
    return dict(
        updates=len(values),
        manual=values.count('manual'),
        unknown=values.count('unknown'),
        rate=values.count('manual') / len(values) if values and 'unknown' not in values else None,
    )
