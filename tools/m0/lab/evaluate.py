import json
import re
from hashlib import sha256
from http.client import HTTPConnection
from http.cookies import SimpleCookie
from pathlib import Path

CALLS = {
    0: {'url', 'exclusive', 'filename', 'size', 'browser', 'input', 'connection', 'request', 'code', 'location'},
    1: {'normalize', 'setFilename', 'setSize', 'redirects', 'get', 'add', 'link'},
    2: {'replace', 'string', 'long'},
}
FEATURE_CALLS = {0: {'matcher', 'registered', 'trim'}, 1: {'matches', 'capture', 'containsHTML', 'pageRegex'}}
ARITY = {
    'IF': 3,
    'RETURN': 1,
    'THROW': 1,
    'ASSIGNMENT': 1,
    'CONDITIONAL_OR': 2,
    'PLUS': 2,
    'MULTIPLY': 2,
    'EQUAL_TO': 2,
}
LITERALS = {
    'INT_LITERAL': ('int', int),
    'LONG_LITERAL': ('long', int),
    'BOOLEAN_LITERAL': ('boolean', bool),
    'STRING_LITERAL': ('java.lang.String', str),
    'NULL_LITERAL': ('<nulltype>', type(None)),
}
ENTRIES = {
    'jd.plugins.hoster.AmazonCloud': ('retry', ['getPage']),
    'jd.plugins.hoster.HightailCom': ('host', ['correctDownloadLink', 'requestFileInformation']),
    'jd.plugins.decrypter.PinterestComShorturl': ('crawl', ['createNewBrowserInstance', 'decryptIt']),
}


class DepthLimit(ValueError):
    pass


def validate(node, depth=0, scope=None, *, features=False):
    if depth > 32:
        raise DepthLimit("invalid IR node")
    if not isinstance(node, list) or len(node) < 3:
        raise ValueError('invalid IR node')
    if scope is None:
        scope = set()
    kind, pos, result_type, *args = node
    if not all(isinstance(v, str) for v in node[:3]) or not re.fullmatch(r'[1-9]\d*:[1-9]\d*', pos):
        raise ValueError('missing type or source position')
    children = args
    if kind in LITERALS:
        if len(args) != 1 or (result_type, type(args[0])) != LITERALS[kind]:
            raise ValueError('bad literal')
        if kind == 'STRING_LITERAL':
            args[0].encode('utf-8')
        if result_type in ('int', 'long'):
            limit = 1 << (31 if result_type == 'int' else 63)
            if not -limit <= args[0] < limit:
                raise ValueError('out-of-range literal')
        return
    if kind == 'IDENTIFIER' or kind == 'VARIABLE':
        if (
            len(args) != (2 if kind == 'VARIABLE' else 1)
            or not isinstance(args[0], str)
            or not re.fullmatch(r'[A-Za-z_]\w*', args[0])
        ):
            raise ValueError('bad variable')
        if kind == 'IDENTIFIER' and args[0] not in scope and args[0] not in {'this', 'super', 'br'}:
            raise ValueError('undeclared variable')
        if kind == 'VARIABLE' and args[0] in scope:
            raise ValueError('duplicate variable')
        children = args[1:]
    elif kind == 'MEMBER_SELECT':
        if args not in (['TRUE'], ['not-found'], ['temporary']) and not (features and args == ['defect']):
            raise ValueError('bad constant')
        return
    elif kind == 'METHOD_INVOCATION':
        if len(args) < 2 or (args[0] not in CALLS.get(len(args) - 2, ())
                and not (features and args[0] in FEATURE_CALLS.get(len(args) - 2, ()))):
            raise ValueError('unsupported call')
        children = args[1:] if args[1] is not None else args[2:]
    elif kind == 'NEW_CLASS':
        if not args or ((args[0], len(args)) not in {('exception', 2), ('exception', 4), ('list', 1)}
                and not (features and len(args) == 3 and args[0] in ('textRegex','registeredRegex'))):
            raise ValueError('unsupported constructor')
        children = args[1:]
    elif kind == 'BLOCK':
        scope = scope.copy()
    elif features and kind == 'ACCOUNT_IS':
        if (result_type != 'boolean' or len(args) != 2 or type(args[1]) is not bool
                or args[0] not in ('FREE', 'PREMIUM', 'LIFETIME')):
            raise ValueError('invalid account category')
        return
    elif features and kind == 'COMPILED_PATTERN':
        if (len(args) != 2 or result_type != 'java.util.regex.Pattern' or not isinstance(args[0], str)
                or type(args[1]) is not int or args[1] not in (0, 2)):
            raise ValueError('invalid compiled pattern')
        return
    elif features and kind in ('LOCAL_ASSIGNMENT', 'NOT_EQUAL_TO'):
        if len(args) != 2:
            raise ValueError('bad fallback arity')
    else:
        if len(args) != ARITY.get(kind):
            raise ValueError('unknown opcode or wrong arity')
        if kind == 'IF' and args[-1] is None:
            children = args[:-1]
    for child in children:
        validate(child, depth + 1, scope, features=features)
    if kind == 'VARIABLE':
        scope.add(args[0])
    if kind == 'LOCAL_ASSIGNMENT' and (
        args[0][0] != 'IDENTIFIER' or {result_type, args[0][2], args[1][2]} != {'java.lang.String'}
    ):
        raise ValueError('invalid string assignment')
    if kind == 'NOT_EQUAL_TO' and (
        result_type != 'boolean' or {args[0][2], args[1][2]} != {'java.lang.String', '<nulltype>'}
    ):
        raise ValueError('invalid null comparison')
    if kind == 'METHOD_INVOCATION' and args[0] == 'replace':
        if args[1] is None or args[1][2] != 'java.lang.String' or result_type != 'java.lang.String':
            raise ValueError('invalid replace target')
        if args[2][0] != 'STRING_LITERAL' or not args[2][3] or args[3][0] != 'STRING_LITERAL':
            raise ValueError('unsupported replacement')
    if kind == 'IF' and args[0][2] != 'boolean':
        raise ValueError('invalid condition')
    if kind == 'CONDITIONAL_OR' and {result_type, args[0][2], args[1][2]} != {'boolean'}:
        raise ValueError('invalid disjunction')
    if kind == 'EQUAL_TO':
        types = {args[0][2], args[1][2]}
        null_check = '<nulltype>' in types and types.isdisjoint({'boolean', 'int', 'long', '', 'void'})
        if result_type != 'boolean' or not (null_check or types == {'boolean'} or types <= {'int', 'long'}):
            raise ValueError('invalid equality')
    if kind == 'PLUS' and {result_type, args[0][2], args[1][2]} != {'java.lang.String'}:
        raise ValueError('invalid concatenation')
    if kind == 'MULTIPLY':
        operands = {args[0][2], args[1][2]}
        if not operands <= {'int', 'long'} or result_type != ('long' if 'long' in operands else 'int'):
            raise ValueError('invalid product')


def load(path, source, owner, hashes):
    if path.stat().st_size > 65536:
        raise ValueError('oversized IR')
    data = path.read_bytes()
    if sha256(data).hexdigest() != hashes.get(path.name):
        raise ValueError('unapproved IR')
    version, revision, cls, digest, entries = json.loads(data)
    if (version, revision, cls, digest) != ('m0.1', 'r54386', owner, sha256(source.read_bytes()).hexdigest()):
        raise ValueError('wrong provenance')
    if [name for name, _, _ in entries] != ENTRIES[owner][1]:
        raise ValueError('incorrect entry points')
    for _, params, body in entries:
        if any(not isinstance(p, str) for p in params) or len(set(params)) != len(params):
            raise ValueError('invalid parameters')
        validate(body, scope=set(params))
    return {name: (params, body) for name, params, body in entries}


class Returned(Exception):
    pass


class PluginFailure(Exception):
    pass


class Runtime:
    def __init__(self, case, port):
        self.case = case
        self.port = port
        self.result = dict(error=None, retry_ms=None)
        self.response = {}

    def request(self, url):
        retry = self.case['job'] == 'retry'
        if self.case['job'] == 'host' or url != self.case['url'] or self.response:
            raise ValueError('unexpected GET')
        path, headers = ('/start' if retry else '/m0a'), {}
        for attempt in range(2):
            conn = HTTPConnection('127.0.0.1', self.port, timeout=2)
            try:
                conn.request('GET', path, headers=headers)
                resp = conn.getresponse()
                self.response = dict(code=resp.status, location=resp.getheader('Location'))
                cookie = SimpleCookie(resp.getheader('Set-Cookie', ''))
                if cookie:
                    self.result['cookie'] = 'flow' in cookie if retry else cookie['fixture'].value == 'ok'
                    headers['Cookie'] = '; '.join(f'{k}={v.coded_value}' for k, v in cookie.items())
                body = resp.read(1024).decode()
                if retry and attempt == 0 and resp.status == 302 and self.response['location'] == '/next':
                    path = '/next'
                    continue
                return body
            finally:
                conn.close()
        raise ValueError('too many redirects')

    def invoke(self, name, target, *args):
        result = self.result
        if (
            name in ('url', 'normalize', 'string', 'long', 'filename', 'size', 'setFilename', 'setSize', 'input')
            and target is not self.case
        ):
            raise ValueError('unexpected input receiver')
        if name in ('browser', 'exclusive', 'redirects', 'get', 'request', 'location') and target is not self:
            raise ValueError('unexpected browser receiver')
        if name == 'connection' and target is not self and target is not self.response:
            raise ValueError('unexpected connection receiver')
        if name == 'code' and target is not self.response:
            raise ValueError('unexpected response receiver')
        match name:
            case 'url':
                return result['normalized']
            case 'replace':
                return target.replace(*args)
            case 'normalize':
                result['normalized'] = args[0]
            case 'exclusive':
                result['exclusive'] = True
            case 'string' | 'long':
                return self.case.get(*args)
            case 'filename' | 'size':
                return result[name]
            case 'setFilename':
                result['filename'] = args[0]
            case 'setSize':
                result['size'] = args[0]
            case 'browser':
                return self
            case 'redirects':
                result['follow'] = args[0]
            case 'input':
                return self.case['url']
            case 'get':
                return self.request(args[0])
            case 'connection' | 'request':
                return self.response
            case 'code' | 'location':
                return self.response[name]
            case 'link':
                return args[0]
            case 'add':
                target.append(args[0])
                return True
            case _:
                raise ValueError('unsupported API')

    def evaluate(self, node, env):
        if node is None:
            return None
        op, _, typ, *args = node

        def value(child):
            return self.evaluate(child, env)

        if op in LITERALS or op == 'MEMBER_SELECT':
            return args[0]
        match op:
            case 'BLOCK':
                env = env.copy()
                for child in args:
                    value(child)
            case 'VARIABLE':
                env[args[0]] = value(args[1])
            case 'IDENTIFIER':
                return env[args[0]]
            case 'IF':
                return value(args[1] if value(args[0]) else args[2])
            case 'EQUAL_TO':
                return value(args[0]) == value(args[1])
            case 'CONDITIONAL_OR':
                return value(args[0]) or value(args[1])
            case 'PLUS':
                return ''.join('null' if s is None else s for s in map(value, args))
            case 'MULTIPLY':
                sign = 1 << (31 if typ == 'int' else 63)
                return (value(args[0]) * value(args[1]) + sign) % (2 * sign) - sign
            case 'METHOD_INVOCATION':
                return self.invoke(args[0], *map(value, args[1:]))
            case 'NEW_CLASS':
                if args[0] == 'list':
                    return []
                return PluginFailure(value(args[1]), value(args[3]) if len(args) > 2 else None)
            case 'RETURN':
                raise Returned(value(args[0]))
            case 'THROW':
                raise value(args[0])
            case 'ASSIGNMENT':
                self.result['candidate'] = value(args[0])
            case _:
                raise ValueError('unsupported opcode')

    def execute(self, entry, *args):
        params, body = entry
        env = dict(this=self, br=self, super=self)
        env.update(zip(params, args, strict=True))
        try:
            self.evaluate(body, env)
        except Returned as ret:
            return ret.args[0]

    def run(self, methods):
        case = self.case
        result = self.result
        try:
            if case['job'] == 'host':
                result.update(
                    normalized=case['url'],
                    candidate=None,
                    exclusive=False,
                    follow=False,
                    filename=case.get('filename'),
                    size=case.get('size', -1),
                )
                self.execute(methods['correctDownloadLink'], case)
                result['available'] = self.execute(methods['requestFileInformation'], case)
            elif case['job'] == 'crawl':
                result.update(links=[], cookie=False)
                if (
                    self.execute(methods['createNewBrowserInstance']) is not self
                    or result.get('follow') is not False
                ):
                    raise ValueError('automatic redirects not supported')
                result['links'] = self.execute(methods['decryptIt'], case, None)
            elif case['job'] == 'retry':
                result['cookie'] = False
                self.execute(methods['getPage'], self, case['url'])
            else:
                raise ValueError('unknown case')
        except PluginFailure as error:
            result['error'], result['retry_ms'] = error.args
        if case['job'] == 'host':
            plan = dict(
                url=result.pop('candidate'),
                filename=result.pop('filename'),
                size=result.pop('size'),
                transfer_allowed=False,
            )
            result['plan'] = plan if plan['url'] else None
        return result


def programs(root, hashes):
    result = {}
    for owner, (job, _) in ENTRIES.items():
        path = Path(*owner.split('.'))
        result[job] = load(
            root / path.parts[-2] / path.with_suffix('.json').name,
            Path('/inputs/trunk/src') / path.with_suffix('.java'),
            owner,
            hashes,
        )
    return result
