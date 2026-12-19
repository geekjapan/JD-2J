"""Propose a reviewed, public-safe repair for a failed private batch. No push or merge."""

import argparse
import json
from pathlib import Path
import re
import subprocess
import sys
from urllib.parse import quote

from compiler.lower import Rejected
from compiler.review import propose

REPO = 'geekjapan/JD-2J'


def github(path, body=None):
    cmd = ['gh', 'api', '--hostname', 'github.com', 'repos/' + REPO + '/' + path]
    payload = b''
    if body is not None:
        cmd += ['--method', 'POST', '--input', '-']
        payload = json.dumps(body).encode()
    result = subprocess.run(cmd, input=payload, capture_output=True, check=True, timeout=30)
    return json.loads(result.stdout)


def require_frozen(branch):
    # GitHub accepts a branch, not an expected SHA, when opening a PR.
    rules = github('rules/branches/' + quote(branch, safe=''))
    required = {'update', 'deletion'}
    guards = {}
    for rule in rules:
        if rule.get('ruleset_source_type') != 'Repository' or rule.get('ruleset_source') != REPO:
            continue
        key = rule.get('ruleset_id')
        if type(key) is int and key > 0:
            guards.setdefault(key, set()).add(rule['type'])
    for key, kinds in guards.items():
        if required <= kinds:
            detail = github('rulesets/' + str(key))
            if (
                detail.get('id') == key
                and detail.get('enforcement') == 'active'
                and detail.get('target') == 'branch'
                and detail.get('bypass_actors') == []
                and required <= {r['type'] for r in detail['rules']}
            ):
                return
    raise Rejected('mutable_branch')


def draft(index, owner, runtime, approved_head, *, submit=False):
    if not re.fullmatch('[a-f0-9]{40}', approved_head) or runtime not in ('dsl', 'wasm'):
        raise Rejected('invalid_repair')
    data = json.loads(index.read_bytes())
    if data['schema'] != '1.0':
        raise Rejected('unknown_batch')
    variant = data['records'][owner]['variants'][runtime]
    branch = 'repair/' + approved_head[:12]

    def create(repository_full_name, **request):
        if repository_full_name != REPO or request['head'] != branch or request['draft'] is not True:
            raise Rejected('invalid_repair')
        if not submit:
            return request
        require_frozen(branch)
        ref = github('git/ref/heads/' + branch)
        if ref['object']['type'] != 'commit' or ref['object']['sha'] != approved_head:
            raise Rejected('unapproved_branch')
        pr = github('pulls', request)
        if (
            pr['draft'] is not True
            or pr['head']['ref'] != branch
            or pr['head']['sha'] != approved_head
            or pr['head']['repo']['full_name'] != REPO
            or pr['base']['ref'] != 'main'
        ):
            raise Rejected('inspect_draft_before_retry')
        return dict(number=int(pr['number']), draft=True)

    return propose(variant, approved_head, {branch: approved_head}, create)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('index', type=Path)
    parser.add_argument('owner')
    parser.add_argument('runtime', choices=('dsl', 'wasm'))
    parser.add_argument('--approved-head', required=True)
    parser.add_argument(
        '--submit-authorized', action='store_true', help='requires explicit publication approval'
    )
    args = parser.parse_args()
    try:
        print(
            json.dumps(
                draft(args.index, args.owner, args.runtime, args.approved_head, submit=args.submit_authorized)
            )
        )
    except Rejected as error:
        sys.exit(error.reason)
    except (OSError, KeyError, TypeError, ValueError, subprocess.SubprocessError):
        sys.exit('repair unavailable, inspect existing drafts before retrying')
