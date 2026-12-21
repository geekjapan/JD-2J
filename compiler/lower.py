"""Lower the bounded, resolved tree emitted by Translate.java into observation IR or a reviewed single-link crawler."""

from dataclasses import dataclass
from hashlib import sha256
import json

from tools.m0.lab.evaluate import DepthLimit, ENTRIES, validate

ROUTES = {
    'host': ('hoster', 'fetch_metadata', ['metadata', 'session']),
    'crawl': ('crawler', 'crawl_links', ['http', 'links', 'session']),
    'retry': ('hoster', 'check_availability', ['http', 'session']),
    'normalize': ('resolver', 'normalize_url', []),
}

SIGNATURES = {
    'correctDownloadLink': ('(jd.plugins.DownloadLink)void', ['link']),
    'requestFileInformation': ('(jd.plugins.DownloadLink)jd.plugins.DownloadLink.AvailableStatus', ['link']),
    'createNewBrowserInstance': ('()jd.http.Browser', []),
    'decryptIt': (
        '(jd.plugins.CryptedLink,jd.controlling.ProgressController)java.util.ArrayList',
        ['crypted', 'unused'],
    ),
    'getPage': ('(jd.http.Browser,java.lang.String)void', ['browser', 'input']),
    'normalize': ('(java.lang.String)java.lang.String', ['input']),
}


class Rejected(ValueError):
    def __init__(self, reason, pos=None):
        self.reason = reason
        self.position = pos
        super().__init__(f'{reason} at {pos}' if pos else reason)


def require(condition, source, reason='semantic_mismatch'):
    if not condition:
        raise Rejected(reason, source[1])


def emit(src, op, typ='void', *args, **fields):
    line, column = map(int, src[1].split(':'))
    result = dict(op=op, type=typ, at=dict(line=line, column=column), **fields)
    if args:
        result['args'] = list(args)
    return result


@dataclass(frozen=True)
class Bound:
    role: str
    name: str = ''
    typ: str = ''


class Lower:
    signatures = SIGNATURES
    features = False

    def __init__(self, single_link=False):
        self.single_link = single_link
        self.locals = 0
        self.branches = []
        self.created_list = False

    def method(self, entry):
        name, params, body, pos, signature, dependencies = entry
        self.method_name = name
        expected, roles = self.signatures[name]
        if signature != expected or len(params) != len(roles):
            raise Rejected('unsupported_signature', pos)
        if not isinstance(dependencies, list) or dependencies != sorted(set(dependencies)):
            raise Rejected('unresolved_dependency', pos)
        try:
            validate(body, scope=set(params), features=self.features)
        except DepthLimit as error:
            raise Rejected('limit' if name in ('getMaxChunks', 'isResumeable') else 'invalid_tree', pos) from error
        except ValueError as error:
            raise Rejected('invalid_tree', pos) from error
        if name == 'createNewBrowserInstance':
            if (
                body[0] != 'BLOCK'
                or body[-1][0] != 'RETURN'
                or any(s[0] in ('IF', 'RETURN') for s in body[3:-1])
            ):
                raise Rejected('unsupported_control_flow', pos)
        env = {key: Bound(role) for key, role in zip(params, roles, strict=True)}
        env.update({'this': Bound('self'), 'super': Bound('base')})
        # javac separately checks that an implicit br is the Plugin field.
        env.setdefault('br', Bound('browser'))
        return self.block(body, env)

    @staticmethod
    def receiver(node, env, role, src):
        require(
            node is not None and node[0] == 'IDENTIFIER' and env.get(node[3], Bound('')).role == role, src
        )

    def expr(self, src, env):
        kind, _, typ, *a = src
        if kind in ('STRING_LITERAL', 'BOOLEAN_LITERAL', 'INT_LITERAL', 'LONG_LITERAL'):
            literal = {'int': 'i32', 'long': 'i64', 'boolean': 'bool', 'java.lang.String': 'text'}[typ]
            value = str(a[0]).lower() if literal == 'bool' else str(a[0])
            if literal == 'text' and not value:
                return emit(src, 'text', 'string')
            return emit(src, literal, 'string' if literal == 'text' else literal, text=value)
        if kind == 'IDENTIFIER':
            ref = env.get(a[0])
            require(ref is not None, src, 'unresolved_dependency')
            if ref.role == 'input':
                return emit(src, 'input', 'string')
            require(ref.role == 'local', src)
            return emit(src, 'var', ref.typ, name=ref.name)
        if kind == 'METHOD_INVOCATION':
            op, target, *args = a
            if op == 'replace':
                return emit(src, op, 'string', self.expr(target, env), *(self.expr(v, env) for v in args))
            if op == 'input':
                self.receiver(target, env, 'crypted', src)
                return emit(src, 'input', 'string')
            if op in ('string', 'long', 'url', 'filename', 'size'):
                self.receiver(target, env, 'link', src)
                if op in ('string', 'long'):
                    require(args[0][0] == 'STRING_LITERAL', src)
                    key = self.expr(args[0], env)
                    if op == 'string':
                        require(args[1][0] == 'NULL_LITERAL', src)
                        return emit(src, 'property.text', 'optional', key)
                    return emit(src, 'property.long', 'i64', key, self.wide(args[1], env))
                mapped = {
                    'url': ('normalized', 'string'),
                    'filename': ('previous.name', 'optional'),
                    'size': ('previous.size', 'i64'),
                }
                return emit(src, *mapped[op])
            if op == 'code':
                require(
                    target is not None and target[0] == 'METHOD_INVOCATION' and target[3] == 'connection', src
                )
                browser = target[4]
                if browser is not None and browser[0] == 'METHOD_INVOCATION' and browser[3] == 'request':
                    browser = browser[4]
                self.receiver(browser, env, 'browser', src)
                return emit(src, 'http.status', 'i32')
            if op == 'location':
                self.receiver(target, env, 'browser', src)
                return emit(src, 'redirect', 'optional')
            raise Rejected('unsupported_api', src[1])
        if kind == 'EQUAL_TO' and any(n[0] == 'NULL_LITERAL' for n in a):
            other = a[1] if a[0][0] == 'NULL_LITERAL' else a[0]
            arg = self.expr(other, env)
            require(arg['type'] == 'optional', src)
            return emit(src, 'is.null', 'bool', arg)
        if kind in ('PLUS', 'EQUAL_TO', 'MULTIPLY', 'CONDITIONAL_OR'):
            left, right = (self.expr(n, env) for n in a)
            if kind == 'PLUS':

                def render(n, v):
                    return emit(n, 'render', 'string', v) if v['type'] == 'optional' else v

                return emit(src, 'concat', 'string', render(a[0], left), render(a[1], right))
            if kind == 'EQUAL_TO':
                if left['type'] != right['type']:
                    left, right = (self.wide(n, env) for n in a)
                require(left['type'] in ('i32', 'i64', 'bool'), src)
                return emit(src, 'eq', 'bool', left, right)
            if kind == 'CONDITIONAL_OR':
                return emit(src, 'or', 'bool', left, right)
            return emit(src, 'multiply', 'i64' if typ == 'long' else 'i32', left, right)
        raise Rejected('unsupported_syntax', src[1])

    def wide(self, node, env):
        v = self.expr(node, env)
        require(v['type'] in ('i32', 'i64'), node)
        return emit(node, 'widen', 'i64', v) if v['type'] == 'i32' else v

    def text(self, node, env):
        v = self.expr(node, env)
        require(v['type'] in ('string', 'optional'), node)
        return emit(node, 'required', 'string', v) if v['type'] == 'optional' else v

    def block(self, source, outer):
        env = outer.copy()
        result = []
        for item in source[3:] if source[0] == 'BLOCK' else [source]:
            if result and result[-1]['op'] in ('return', 'not.found', 'temporary'):
                raise Rejected('unreachable', item[1])
            result.extend(self.statement(item, env))
        return result

    def statement(self, src, env):
        kind, pos, _, *a = src
        if kind == 'VARIABLE':
            name, init = a
            if init[0] == 'NEW_CLASS' and init[3] == 'list':
                require(self.method_name == 'decryptIt' and not self.created_list, src)
                self.created_list = True
                env[name] = Bound('list')
                return []
            if init[0] == 'METHOD_INVOCATION' and init[3] == 'browser':
                require(self.method_name == 'createNewBrowserInstance', src)
                self.receiver(init[4], env, 'base', src)
                env[name] = Bound('browser')
                return []
            value = self.expr(init, env)
            self.locals += 1
            key = f'v{self.locals}'
            env[name] = Bound('local', key, value['type'])
            return [emit(src, 'let', 'void', value, name=key)]
        if kind == 'IF':
            self.branches.append(pos)
            then = self.block(a[1], env)
            other = self.block(a[2], env) if a[2] else []
            require(bool(then), src, 'unsupported_control_flow')
            branch = emit(src, 'if', 'void', self.expr(a[0], env), body=then)
            if other:
                branch['else'] = other
            return [branch]
        if kind == 'THROW':
            exc = a[0]
            require(exc[0] == 'NEW_CLASS' and exc[3] == 'exception' and exc[4][0] == 'MEMBER_SELECT', src)
            if exc[4][3] == 'not-found' and len(exc) == 5:
                return [emit(src, 'not.found')]
            require(exc[4][3] == 'temporary' and len(exc) == 7 and exc[5][0] == 'STRING_LITERAL', src)
            return [emit(src, 'temporary', 'void', self.wide(exc[6], env))]
        if kind == 'ASSIGNMENT':
            require(self.method_name == 'requestFileInformation', src)
            return [emit(src, 'candidate', 'void', self.text(a[0], env))]
        if kind == 'RETURN':
            if self.method_name == 'createNewBrowserInstance':
                self.receiver(a[0], env, 'browser', src)
                return []
            if self.method_name == 'decryptIt':
                self.receiver(a[0], env, 'list', src)
                return [emit(src, 'return')]
            if self.method_name == 'normalize':
                op = 'link' if self.single_link else 'normalize'
                return [emit(src, op, 'void', self.text(a[0], env)), emit(src, 'return')]
            require(
                self.method_name == 'requestFileInformation'
                and a[0][0] == 'MEMBER_SELECT'
                and a[0][3] == 'TRUE',
                src,
            )
            return [emit(src, 'available'), emit(src, 'return')]
        if kind == 'METHOD_INVOCATION':
            op, target, *args = a
            if op in ('normalize', 'setFilename', 'setSize'):
                self.receiver(target, env, 'link', src)
                if op == 'setSize':
                    return [emit(src, 'size', 'void', self.wide(args[0], env))]
                return [
                    emit(
                        src,
                        'filename' if op == 'setFilename' else 'normalize',
                        'void',
                        self.text(args[0], env),
                    )
                ]
            if op == 'exclusive':
                self.receiver(target, env, 'self', src)
                return [emit(src, 'exclusive')]
            if op in ('redirects', 'get'):
                self.receiver(target, env, 'browser', src)
                return [
                    emit(src, 'follow' if op == 'redirects' else 'visit', 'void', self.expr(args[0], env))
                ]
            if op == 'add':
                self.receiver(target, env, 'list', src)
                link = args[0]
                require(link[0] == 'METHOD_INVOCATION' and link[3] == 'link' and link[4] is None, src)
                return [emit(src, 'link', 'void', self.text(link[5], env))]
            raise Rejected('unsupported_api', pos)
        raise Rejected('unsupported_syntax', pos)


def checked_methods(typed, source, provenance, format_version):
    if len(typed) > 1 << 20 or len(source) > 2 << 20:
        raise Rejected('limit')
    version, revision, owner, digest, methods = json.loads(typed)
    if (
        version != format_version
        or digest != sha256(source).hexdigest()
        or digest != provenance['sha256']
        or revision != provenance['revision']
        or not ('/' + provenance['file']).endswith('/' + owner.replace('.', '/') + '.java')
    ):
        raise Rejected('source_mismatch')
    return owner, methods


def translate(typed, source, provenance, origins, pattern, plugin_id, *, single_link=False):
    owner, methods = checked_methods(typed, source, provenance, 'typed/1')
    job, names = ENTRIES.get(owner, ('normalize', ['normalize']))
    if [m[0] for m in methods] != names:
        raise Rejected('unsupported_entry')
    kind, method, features = ROUTES[job]
    if single_link:
        if job != 'normalize':
            raise Rejected('unsupported_entry')
        kind, method, features = 'crawler', 'crawl_links', ['links']
    schema = '1.0' if single_link else '1.1'
    return document(
        Lower(single_link), methods, provenance, origins, pattern, plugin_id, schema, kind, method, features
    )


def document(lower, methods, provenance, origins, pattern, plugin_id, schema, kind, method, features):
    body = []
    for entry in methods:
        body.extend(lower.method(entry))
    manifest = dict(
        schema='1.0',
        api='1.0',
        id=plugin_id,
        version='1.0.0',
        kind=kind,
        runtime='dsl',
        methods=[method],
        pattern=pattern,
        source=provenance,
        permissions=dict(origins=sorted(set(origins)), features=features),
        limits=dict(
            memory_bytes=8388608,
            requests=4 if 'http' in features else 0,
            response_bytes=65536,
            steps=1024,
            millis=2000,
        ),
    )
    report = dict(
        methods=[dict(name=m[0], at=m[3], signature=m[4], dependencies=m[5]) for m in methods],
        branches=lower.branches,
    )
    return dict(schema=schema, manifest=manifest, functions=[dict(method=method, body=body)]), report
