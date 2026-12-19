"""Join the pinned source inventory, typed references and offline runtime registrations."""

import argparse
import csv
import json
import re
from base64 import b64decode
from collections import Counter, defaultdict
from hashlib import sha256
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
API = (
    'jd.plugins.Plugin',
    'jd.plugins.PluginForHost',
    'jd.plugins.PluginForDecrypt',
    'jd.http.Browser',
    'jd.plugins.BrowserAdapter',
    'jd.plugins.DownloadLink',
    'jd.plugins.download.DownloadInterface',
    'jd.plugins.Account',
    'jd.plugins.AccountInfo',
    'org.jdownloader.plugins.controller.PluginClassLoader',
    'jd.plugins.PluginException',
    'jd.plugins.FilePackage',
    'jd.plugins.CryptedLink',
    'jd.controlling.ProgressController',
)
CALL = {'call', 'new', 'reference'}
PARENT = {'extends', 'implements'}
DOMAIN = re.compile(r'(?=.{1,253}$)(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}')


def rows(path):
    with path.open(encoding='utf-8', newline='') as handle:
        yield from csv.DictReader(handle, delimiter='\t')


def index(table):
    by_name = {}
    for row in table:
        if row['class'] in by_name:
            raise ValueError('duplicate class')
        by_name[row['class']] = row
    return by_name


def impact(reverse, target):
    visited, pending = {target}, [target]
    while pending:
        for user in reverse.get(pending.pop(), ()):
            if user not in visited:
                visited.add(user)
                pending.append(user)
    return visited - {target}


def component(target):
    if target.startswith(('java.', 'javax.', 'org.w3c.', 'org.xml.')) or target == 'Array':
        return 'JDK'
    if target.startswith('org.appwork.'):
        return 'AppWork'
    if target.startswith(('jd.http.', 'jd.parser.', 'jd.nutils.')):
        return 'JDBrowser'
    if target.startswith(('jd.', 'org.jdownloader.')):
        return 'JDownloader'
    return 'other'


def features(target, method):
    name = method.partition('(')[0]
    if target.startswith('java.lang.reflect.') or (
        target == 'java.lang.Class'
        and name.startswith(('getDeclared', 'getMethod', 'getField', 'newInstance', 'getConstructor'))
    ):
        yield 'reflection'
    if (target, name) in {('java.lang.Class', 'forName'), ('java.lang.ClassLoader', 'loadClass')} or (
        'PluginClassLoader' in target and name
    ):
        yield 'loading'
    if target.startswith(('java.awt.', 'javax.swing.', 'org.jdownloader.gui.')):
        yield 'gui'
    if target in ('java.lang.System', 'java.lang.Runtime') and name in ('loadLibrary', 'load'):
        yield 'native'
    if target == 'java.lang.ProcessBuilder' or (target, name) == ('java.lang.Runtime', 'exec'):
        yield 'process'
    if target.startswith(('javax.script.', 'org.mozilla.javascript.', 'org.jdownloader.scripting.')):
        yield 'javascript'
    if target.startswith(('jd.parser.Regex', 'java.util.regex.')) or name in (
        'getRegex',
        'matches',
        'replaceAll',
    ):
        yield 'regex'
    if target.startswith('jd.parser.html.') or 'HTML' in name:
        yield 'html'
    if 'captcha' in (target + name).lower():
        yield 'captcha'
    if target.startswith(('jd.plugins.Account', 'jd.controlling.AccountController')) or name.lower().startswith(
        'login'
    ):
        yield 'account'
    if any(word in (target + name).lower() for word in ('cookie', 'session')):
        yield 'session'
    if name in {
        'getNewPluginForHostInstance',
        'getNewPluginForDecryptInstance',
        'getPluginForHost',
        'getPluginForDecrypt',
    }:
        yield 'plugin-lookup'
    if target == 'jd.http.Browser' and name in ('getPage', 'postPage', 'openGetConnection', 'submitForm'):
        yield 'http'
    if target.startswith(('javax.crypto.', 'java.security.')):
        yield 'crypto'


def classify(registered, branches, tags):
    if not registered:
        return 'L5', 'not selected by registry'
    if tags & {'unresolved', 'process', 'native'}:
        return 'L5', 'manual investigation'
    if tags & {'gui', 'reflection', 'loading', 'javascript', 'captcha', 'plugin-lookup'}:
        return 'L4', 'Java or dynamic dependency'
    if branches >= 40 or 'crypto' in tags:
        return 'L3', 'complex flow or crypto'
    if branches > 6 or tags & {'session', 'account', 'inter-plugin', 'http'}:
        return 'L2', 'state, integration or branching'
    return 'L1', 'small static footprint'


def analyze(edges, candidates, nodes):
    locations, parents, dependents = {}, defaultdict(set), defaultdict(set)
    uses, sites = defaultdict(set), Counter()
    totals, tags = Counter(), defaultdict(set)
    symbols = {
        key: dict(kind=node['kind'], position=node['position'], role='declaration', owner=key)
        for key, node in nodes.items()
    }
    for row in edges:
        src, kind, target, method = (row[k] for k in ('source', 'kind', 'target', 'method'))
        if src not in nodes:
            raise ValueError('edge without source')
        if not target or not row['target_kind'] or not row['position']:
            raise ValueError('edge without target evidence')
        totals[kind] += 1
        if kind.startswith('unresolved'):
            tags[src].add('unresolved')
            symbols.setdefault(
                target, dict(kind='UNRESOLVED', position=row['position'], role='unresolved', reason=kind)
            )
            continue
        if target not in symbols:
            owner = target
            while owner not in nodes and '.' in owner:
                owner = owner.rsplit('.', 1)[0]
            symbols[target] = dict(
                kind=row['target_kind'],
                position=row['position'],
                owner=owner if owner in nodes else target,
                role='nested' if owner in nodes else 'external',
                component=component(target),
            )
        if symbols[target]['kind'] != row['target_kind'] or row['target_kind'] == 'UNRESOLVED':
            raise ValueError('inconsistent target kind')
        resolved = symbols[target]['owner']
        if resolved != src:
            dependents[resolved].add(src)
            if resolved in candidates:
                tags[src].add('inter-plugin')
        if kind in PARENT:
            parents[target].add(src)
        detected = set(features(target, method))
        tags[src].update(detected)
        if src not in candidates:
            continue
        metrics = ['dependency:' + component(target)] + ['feature:' + key for key in detected]
        if kind in CALL:
            metrics.extend(['owner:' + target, 'api:' + target + '#' + method])
        if kind in PARENT:
            metrics.append('parent:' + target)
        for metric in metrics:
            sites[metric] += 1
            uses[metric].add(src)
            locations.setdefault(metric, row['position'])
    metrics = {
        key: dict(sites=count, classes=len(uses[key]), sample=locations[key]) for key, count in sites.items()
    }
    return totals, tags, parents, dependents, metrics, symbols


def report(analysis, registry, ledger, candidate_file, dest):
    if dest.resolve().is_relative_to(ROOT):
        raise ValueError('write private inventory outside the repository')
    expected = json.loads((ROOT / 'docs/verification/data/plugins.json').read_bytes())['sha256']
    inputs = {'candidates.tsv': candidate_file, 'registry.tsv': registry, 'rights.jsonl': ledger}
    for filename in ('nodes.tsv', 'edges.tsv', 'errors.tsv'):
        inputs[filename] = analysis / filename
    for key, path in inputs.items():
        if sha256(path.read_bytes()).hexdigest() != expected[key]:
            raise ValueError(f'{key}: different experiment input, review before reporting')
    candidates = index(rows(candidate_file))
    active = {k for k, v in candidates.items() if v['status'] == 'candidate'}
    nodes = index(rows(analysis / 'nodes.tsv'))
    if not candidates.keys() <= nodes.keys() or list(rows(analysis / 'errors.tsv')):
        raise ValueError('missing class or unresolved compiler diagnostics')
    with ledger.open(encoding='utf-8') as file:
        rights = {}
        for line in file:
            row = json.loads(line)
            if row['project'] == 'trunk':
                if row['path'] in rights or row['revision'] != 54386 or row['redistribution'] != 'HOLD':
                    raise ValueError('duplicate or unexpected upstream rights record')
                rights[row['path']] = row
    reg = defaultdict(list)
    records = list(rows(registry))
    names, labels = set(), set()
    for row in records:
        if row['class'] not in active or int(row['version']) <= 0:
            raise ValueError('unexplained registration or unexpanded revision')
        b64decode(row['pattern64'], validate=True).decode()
        names.add(row['name'])
        labels.update(s.lower() for s in row['sites'].split(',') if s)
        reg[row['class']].append(row)
    absent = active - reg.keys()
    if absent != {'jd.plugins.hoster.DailyMotionCom', 'jd.plugins.hoster.UpdateRequiredHostPlugin'}:
        raise ValueError('registry differences need review')
    totals, tags, parents, reverse, metrics, symbols = analyze(rows(analysis / 'edges.tsv'), active, nodes)
    dest.mkdir(mode=0o700)
    levels, registrations = Counter(), Counter()
    with (dest / 'inventory.jsonl').open('x', encoding='utf-8') as out:
        for key, item in sorted(candidates.items()):
            node = nodes[key]
            if node['file'] != item['file']:
                raise ValueError('inconsistent source position')
            right = rights['src/' + item['file']]
            body = dict(
                item,
                sha256=right['sha256'],
                revision=right['revision'],
                last_change=right['last_change'],
                rights=right['redistribution'],
                ledger_path=right['path'],
                registration=node['registration'],
                entries=reg.get(key, []),
                branches=int(node['branches']),
                signals=sorted(tags[key]),
            )
            if key in active:
                registrations[node['registration']] += 1
                level, reason = classify(key in reg, body['branches'], tags[key])
                body.update(level=level, reason=reason)
                levels[level] += 1
            out.write(json.dumps(body, sort_keys=True) + '\n')
    affected = {}
    for name in [
        'jd.plugins.PluginForHost',
        'jd.plugins.PluginForDecrypt',
        'jd.plugins.DownloadConnectionVerifier',
        'org.jdownloader.plugins.components.XFileSharingProBasic',
        'jd.http.Browser',
    ]:
        affected[name] = dict(
            direct=len(reverse[name] & active),
            total=len(impact(reverse, name) & active),
            subclasses=len(parents[name] & active),
            descendants=len(impact(parents, name) & active),
        )
    ranked = sorted(
        (k for k in metrics if k.startswith('api:jd.') or k.startswith('api:org.jdownloader.')),
        key=lambda k: (-metrics[k]['classes'], -metrics[k]['sites'], k),
    )
    selected = {k for k in metrics if k.startswith(('dependency:', 'feature:'))} | set(ranked[:12])
    selected.update('owner:' + name for name in API)
    registration = dict(
        total=len(records),
        unique_entries=len({tuple(r.values()) for r in records}),
        unique_class_name=len({(r['class'], r['name']) for r in records}),
        names=len(names),
        by_kind=Counter(candidates[r['class']]['kind'] for r in records),
        labels=len(labels),
        domains=sum(bool(DOMAIN.fullmatch(v)) for v in labels),
        empty_patterns=sum(not r['pattern64'] for r in records),
        classes=len(reg),
        absent=sorted(absent),
        declaration=registrations,
    )
    summary = dict(
        candidates=len(active),
        scanned=len(candidates),
        nodes=len(nodes),
        graph_roles=Counter(v['role'] for v in symbols.values()),
        graph_kinds=Counter(v['kind'] for v in symbols.values()),
        edges=totals,
        levels=levels,
        registration=registration,
        impact=affected,
        metrics={k: metrics.get(k, dict(sites=0, classes=0)) for k in sorted(selected)},
    )
    (dest / 'graph-nodes.json').write_text(json.dumps(symbols, sort_keys=True) + '\n')
    (dest / 'metrics.json').write_text(json.dumps(metrics, sort_keys=True) + '\n')
    for graph, name in [(reverse, 'reverse'), (parents, 'inheritance')]:
        (dest / f'{name}.json').write_text(
            json.dumps({k: sorted(v) for k, v in graph.items()}, sort_keys=True) + '\n'
        )
    summary['sha256'] = {name: expected[name] for name in inputs}
    summary['sha256'].update({p.name: sha256(p.read_bytes()).hexdigest() for p in dest.iterdir()})
    (dest / 'summary.json').write_text(json.dumps(summary, sort_keys=True, indent=2) + '\n')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    for parameter in ('analysis', 'registry', 'ledger', 'candidates', 'destination'):
        parser.add_argument(parameter, type=Path)
    args = parser.parse_args()
    report(args.analysis, args.registry, args.ledger, args.candidates, args.destination)
