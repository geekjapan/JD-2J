"""Lower one reviewed, offline Java method. Registered patterns come from the pinned Java loader."""

from compiler.lower import Bound, Lower, Rejected, SIGNATURES, checked_methods, document, emit, require

STRING = 'java.lang.String'
RESUME = 'isResumeable'
CHUNKS = 'getMaxChunks'
CAPTURE = 'pageCapture'
ACCOUNT_MODES = ('GUEST', 'FREE', 'PREMIUM', 'LIFETIME')
POLICY_RESULTS = {RESUME: 'BOOLEAN_LITERAL', CHUNKS: 'INT_LITERAL'}
SIGNALS = {
    RESUME: ('(jd.plugins.DownloadLink,jd.plugins.Account)boolean', ['unused', 'arg0']),
    CHUNKS: ('(jd.plugins.Account)int', ['arg0']),
    'getFID': ('(jd.plugins.DownloadLink)' + STRING, ['link']),
    'getURLTitle': ('(' + STRING + ')' + STRING, ['arg0']),
    'generateContentURL': ('(' + ','.join([STRING] * 3) + ')' + STRING, ['arg0', 'arg1', 'arg2']),
    'getFileTitle': ('(jd.plugins.CryptedLink,jd.http.Browser)' + STRING, ['crypted', 'unused']),
    # The implicit plugin field br has the role browser, never the selected formal.
    CAPTURE: ('(jd.http.Browser)' + STRING, ['page_arg']),
    'isOffline': ('(jd.http.Browser)boolean', ['browser']),
    'isSelfhosted': ('(jd.http.Browser)boolean', ['browser']),
    'decryptIt': SIGNATURES['decryptIt'],
    'requestFileInformation': SIGNATURES['requestFileInformation'],
}
PAGE = {'isOffline', 'isSelfhosted', CAPTURE}


def common_pattern(pattern, *, terminal=False):
    # The reviewed subset uses flat classes, literal quoting and printable ASCII subjects.
    if not pattern.isascii() or not pattern.isprintable() or len(pattern) > 1024:
        return False
    i, inside, depth = 0, False, 0
    while i < len(pattern):
        c = pattern[i]
        if not inside and pattern.startswith(r'\Q', i):
            end = pattern.find(r'\E', i + 2)
            if end < 0:
                return False
            i = end + 2
            continue
        if c == '\\':
            i += 1
            if i == len(pattern) or pattern[i].isalnum() and pattern[i] not in 'dDsSwW':
                return False
        elif c == '[':
            if inside:
                return False
            inside = True
        elif c == ']':
            if not inside:
                return False
            inside = False
        elif inside and pattern.startswith('&&', i):
            return False
        elif not inside and (
            c == '$' or pattern.startswith('(?', i) and not pattern.startswith(('(?:', '(?i)'), i)
        ):
            return False
        elif terminal and not inside:
            # A trailing $ must bind every alternative, and ^ may only start the expression.
            if (c == '|' and depth == 0) or (c == '^' and i != 0):
                return False
            if c == '(':
                depth += 1
            elif c == ')':
                depth -= 1
                if depth < 0:
                    return False
        i += 1
    return not inside and depth == 0


def end_anchored(pattern):
    # Removing a literal escaped dollar leaves a dangling escape, rejected by common_pattern.
    return len(pattern) <= 1024 and pattern.endswith('$') and common_pattern(pattern[:-1], terminal=True)


def identifier_block(block):
    # Validate the whole body so an eager capture or a write cannot bypass the null guard.
    def check(condition):
        require(condition, block, 'unsupported_syntax')

    def capture(node):
        return node[0] == 'METHOD_INVOCATION' and node[3] == 'capture'

    check(block[0] == 'BLOCK')
    if len(block) == 4:
        check(block[3][0] == 'RETURN' and capture(block[3][3]))
        return block
    check(len(block) in (5, 6, 7))
    local = block[3]
    check(local[0] == 'VARIABLE' and capture(local[4]))

    def same(node):
        return node[0] == 'IDENTIFIER' and node[3] == local[3]

    if len(block) == 5:
        check(block[4][0] == 'RETURN' and same(block[4][3]))
        return block
    branch, *tail = block[4:]
    check(branch[0] == 'IF' and branch[5] is None and tail[-1][0] == 'RETURN')
    test, arm = branch[3:5]
    if arm[0] == 'BLOCK':
        check(len(arm) == 4)
        arm = arm[3]

    check(test[0] in ('EQUAL_TO', 'NOT_EQUAL_TO'))
    check(any(same(x) for x in test[3:]) and any(x[0] == 'NULL_LITERAL' for x in test[3:]))
    original = tail[-1]
    if test[0] == 'NOT_EQUAL_TO':
        check(arm[0] == 'RETURN' and same(arm[3]))
        fallback = tail[0]
        if len(tail) == 1:
            original = arm
        else:
            check(fallback[0] == 'LOCAL_ASSIGNMENT')
    else:
        check(len(tail) == 1)
        fallback = arm
    check(same(original[3]))
    if fallback[0] == 'LOCAL_ASSIGNMENT':
        check(same(fallback[3]))
        fallback = ['RETURN', fallback[1], '', fallback[4]]
    check(fallback[0] == 'RETURN' and capture(fallback[3]))
    missing = ['EQUAL_TO', *test[1:]]
    return [*block[:3], local, [*branch[:3], missing, fallback, None], original]


class Feature(Lower):
    signatures = SIGNALS
    features = True

    def __init__(self, registered, patterns, *, identifier=False):
        super().__init__()
        self.registered = registered
        self.patterns = patterns
        self.anchored = {p for p, _ in patterns if identifier and end_anchored(p)}
        self.used = set()

    def method(self, entry):
        name, params, source = entry[:3]
        require(name in self.signatures, source, 'unsupported_entry')
        init = []
        if name in POLICY_RESULTS:
            self.policy_forms = set()
            self.policy_refs = {'jd.plugins.Account.getType()jd.plugins.Account.AccountType'}
            # Require one synthetic value, including an explicit GUEST for a null Java parameter.
            key = emit(source, 'text', 'string', text='arg0')
            mode = emit(source, 'required', 'string', emit(source, 'property.text', 'optional', key))
            allowed = emit(source, 'text', 'string', text=r'\A(' + '|'.join(ACCOUNT_MODES) + r')\z')
            checked = emit(source, 'capture', 'optional', mode, allowed, emit(source, 'i32', 'i32', text='0'))
            init.append(emit(source, 'let', 'void', emit(source, 'required', 'string', checked), name='mode'))
        if name == CAPTURE:
            require(
                source[0] == 'BLOCK' and len(source) == 4 and source[3][0] == 'RETURN'
                and source[3][3][0] == 'METHOD_INVOCATION' and source[3][3][3] == 'capture'
                and entry[5] == [
                    'jd.http.Browser.getRegex(java.lang.String)jd.parser.Regex',
                    'org.appwork.utils.Regex.getMatch(int)java.lang.String',
                ], source, 'unresolved_dependency',
            )
        if name in PAGE:
            fetch = emit(source, 'http.get', 'string', emit(source, 'input', 'string'))
            init.append(emit(source, 'let', 'void', fetch, name='page'))
        body = super().method(entry)
        if name in POLICY_RESULTS:
            require(source[0] == 'BLOCK' and not source[2] and len(source) == 4 and source[3][0] == 'IF', source)
            def visit(node, modes):
                require(bool(modes), node, 'unsupported_control_flow')
                if node[0] == 'RETURN':
                    return {node[3][3]}
                test, yes, no = node[3:]
                def matching(cond):
                    if cond[0] == 'ACCOUNT_IS':
                        return {cond[3]}
                    return matching(cond[3]) | matching(cond[4])
                selected = matching(test)
                return visit(yes, modes & selected) | visit(no, modes - selected)

            require(len(visit(source[3], set(ACCOUNT_MODES))) > 1, source, 'unsupported_control_flow')
            require(len(self.policy_forms) == 1, source, 'unsupported_syntax')
            require(sorted(self.policy_refs) == entry[5], source, 'unresolved_dependency')
        return init + body

    def block(self, source, outer):
        if self.method_name == 'getFID' and source[0] != 'RETURN':
            source = identifier_block(source)
        return super().block(source, outer)

    def regex(self, node, pattern, flags, full=False):
        # Only individually reviewed expressions are candidates for the bounded RE2 comparison.
        require(
            (pattern, flags) in self.patterns and flags in (0, 2, 32, 34, 322), node, 'unreviewed_pattern'
        )
        require(pattern in self.anchored or common_pattern(pattern), node)
        self.used.add((pattern, flags))
        if full:
            pattern = r'\A(?:' + pattern + r')\z'
        prefix = {0: '', 2: '(?i)', 32: '(?s)', 34: '(?is)', 322: '(?i)'}[flags]
        return emit(node, 'text', 'string', text=prefix + pattern)

    def expr(self, src, env):
        kind, _, typ, *a = src
        if kind == 'ACCOUNT_IS':
            require(self.method_name in POLICY_RESULTS, src, 'unsupported_api')
            category, via_equals = a
            self.policy_forms.add(via_equals)
            self.policy_refs.add('jd.plugins.Account.AccountType.' + category)
            if via_equals:
                self.policy_refs.add('java.lang.Enum.equals(java.lang.Object)boolean')
            mode = emit(src, 'var', 'string', name='mode')
            return emit(src, 'eq', 'bool', mode, emit(src, 'text', 'string', text=category))
        if self.method_name in POLICY_RESULTS:
            require(
                kind == POLICY_RESULTS[self.method_name] or (
                    kind == 'CONDITIONAL_OR' and typ == 'boolean'
                    and all(x[0] in ('ACCOUNT_IS', 'CONDITIONAL_OR') for x in a)
                ), src, 'unsupported_syntax',
            )
        if kind == 'STRING_LITERAL' and self.patterns:
            require(a[0].isascii() and a[0].isprintable(), src)
        if kind == 'IDENTIFIER':
            role = env.get(a[0], Bound('')).role
            if role in ('arg0', 'arg1', 'arg2'):
                return emit(src, 'property.text', 'optional', emit(src, 'text', 'string', text=role))
        if kind != 'METHOD_INVOCATION':
            return super().expr(src, env)
        op, target, *args = a
        if op == 'matcher':
            self.receiver(target, env, 'link', src)
            return emit(src, 'input', 'string')
        if op == 'matches':
            require(target is not None and args[0][0] == 'STRING_LITERAL', src)
            return emit(src, 'find', 'bool', self.text(target, env), self.regex(args[0], args[0][3], 0, True))
        if op == 'containsHTML':
            require(self.method_name in PAGE and args[0][0] == 'STRING_LITERAL', src)
            self.receiver(target, env, 'browser', src)
            return emit(
                src,
                'find',
                'bool',
                emit(src, 'var', 'string', name='page'),
                self.regex(args[0], args[0][3], 34),
            )
        if op == 'capture' and self.method_name == CAPTURE:
            require(
                target is not None and target[0] == 'METHOD_INVOCATION' and target[3] == 'pageRegex'
                and target[5][0] == 'STRING_LITERAL' and args[0][0] == 'INT_LITERAL' and args[0][3] == 0,
                src,
            )
            self.receiver(target[4], env, 'page_arg', src)
            return emit(
                src, 'capture', 'optional', emit(src, 'var', 'string', name='page'),
                self.regex(target[5], target[5][3], 34), self.expr(args[0], env),
            )
        if op == 'capture':
            require(target is not None and target[0] == 'NEW_CLASS' and args[0][0] == 'INT_LITERAL', src)
            ctor, subject, pattern = target[3:]
            if self.method_name == 'getFID':
                require(subject[0] == 'METHOD_INVOCATION' and subject[3] == 'matcher', src, 'unsupported_syntax')
            if ctor == 'registeredRegex' and pattern[0] == 'COMPILED_PATTERN':
                require(self.method_name == 'getFID', src)
                re_literal = self.regex(pattern, *pattern[3:])
            elif ctor == 'registeredRegex':
                require(
                    pattern[0] == 'METHOD_INVOCATION'
                    and pattern[3] == 'registered'
                    and self.registered is not None,
                    src,
                )
                if pattern[4] is not None:
                    self.receiver(pattern[4], env, 'self', src)
                re_literal = self.regex(pattern, *self.registered)
            else:
                require(ctor == 'textRegex' and pattern[0] == 'STRING_LITERAL', src)
                re_literal = self.regex(pattern, pattern[3], 34)
            return emit(
                src, 'capture', 'optional', self.text(subject, env), re_literal, self.expr(args[0], env)
            )
        return super().expr(src, env)

    def trimmed_title(self, src, call, env):
        # Capture once. A missing group is a null receiver, distinct from an empty title.
        replace = call[4]
        require(
            self.method_name == 'getFileTitle'
            and replace is not None
            and replace[0] == 'METHOD_INVOCATION'
            and replace[3] == 'replace',
            call,
        )
        subject, needle, replacement = replace[4:]
        require(
            subject is not None
            and subject[0] == 'METHOD_INVOCATION'
            and subject[3] == 'capture'
            and subject[4] is not None
            and subject[4][0] == 'NEW_CLASS'
            and subject[4][3] == 'registeredRegex'
            and needle[0] == replacement[0] == 'STRING_LITERAL'
            and needle[3],
            replace,
        )
        value = self.expr(subject, env)
        self.locals += 1
        name = f'v{self.locals}'
        ref = emit(subject, 'var', 'optional', name=name)
        replaced = emit(
            replace,
            'replace',
            'string',
            emit(subject, 'required', 'string', ref),
            self.expr(needle, env),
            self.expr(replacement, env),
        )
        return [
            emit(subject, 'let', 'void', value, name=name),
            emit(
                replace,
                'if',
                'void',
                emit(subject, 'is.null', 'bool', ref),
                body=[emit(replace, 'observe.npe'), emit(src, 'return')],
            ),
            emit(src, 'observe.text', 'void', emit(call, 'java.trim', 'string', replaced)),
            emit(src, 'return'),
        ]

    def statement(self, src, env):
        kind, _, _, *a = src
        if self.method_name in POLICY_RESULTS:
            # The Java frontend removes single-statement blocks. Every arm must produce the declared type.
            branch = kind == 'IF' and a[0][0] in ('ACCOUNT_IS', 'CONDITIONAL_OR') and all(
                arm and arm[0] in ('IF', 'RETURN') for arm in a[1:]
            )
            leaf = kind == 'RETURN' and a[0][0] == POLICY_RESULTS[self.method_name]
            require(not src[2] and (branch or leaf), src, 'unsupported_syntax')
        if kind == 'RETURN' and self.method_name not in ('decryptIt', 'requestFileInformation'):
            if a[0][0] == 'NULL_LITERAL':
                return [emit(src, 'observe.null'), emit(src, 'return')]
            if a[0][0] == 'METHOD_INVOCATION' and a[0][3] == 'trim':
                return self.trimmed_title(src, a[0], env)
            v = self.expr(a[0], env)
            if self.method_name == CHUNKS:
                return [emit(src, 'observe.i32', 'void', v), emit(src, 'return')]
            tag = {'string': 'text', 'optional': 'optional', 'bool': 'bool'}.get(v['type'])
            require(tag is not None, src)
            return [emit(src, 'observe.' + tag, 'void', v), emit(src, 'return')]
        if kind == 'THROW' and self.method_name == 'decryptIt':
            exc = a[0]
            require(
                exc[0] == 'NEW_CLASS'
                and exc[3] == 'exception'
                and len(exc) == 5
                and exc[4][0] == 'MEMBER_SELECT'
                and exc[4][3] == 'defect',
                src,
            )
            return [emit(src, 'observe.defect'), emit(src, 'return')]
        if kind == 'METHOD_INVOCATION' and a[0] == 'exclusive' and a[1] is None:
            require(self.method_name == 'requestFileInformation', src)
            return [emit(src, 'exclusive')]
        if (
            kind == 'METHOD_INVOCATION'
            and a[0] == 'add'
            and a[2][0] == 'METHOD_INVOCATION'
            and a[2][3] == 'link'
            and a[2][4] is not None
        ):
            self.receiver(a[2][4], env, 'self', src)
            src = [*src[:5], [*a[2][:4], None, *a[2][5:]]]
        return super().statement(src, env)


def translate(typed, source, provenance, origins, plugin_id, entry, kind, patterns=(), registered=None,
              declaration=None):
    owner, methods = checked_methods(typed, source, provenance, 'features/1')
    if entry == CAPTURE or declaration is not None:
        if (
            entry != CAPTURE or kind != 'crawler' or registered is not None or origins != ['https://fixture.invalid']
            or not declaration or len(methods) != 1
            or declaration != dict(owner=owner, sha256=provenance['sha256'], entry=methods[0][0],
                                   position=methods[0][3], signature=methods[0][4])
        ):
            raise Rejected('unsupported_entry')
        methods[0][0] = CAPTURE
    if entry not in SIGNALS or [m[0] for m in methods] != [entry] or kind not in ('hoster', 'crawler'):
        raise Rejected('unsupported_entry')
    if entry in POLICY_RESULTS and (kind != 'hoster' or registered is not None or origins != ['https://fixture.invalid']):
        raise Rejected('unsupported_entry')
    features = []
    if 'arg0' in SIGNALS[entry][1]:
        features.append('metadata')
    if entry in PAGE:
        features.append('http')
    if entry == 'decryptIt':
        features.append('links')
    if entry == 'requestFileInformation':
        features += ['metadata', 'session']
    method = {'decryptIt': 'crawl_links', 'requestFileInformation': 'fetch_metadata'}.get(
        entry, 'check_availability'
    )
    identifier = kind == 'hoster' and entry == 'getFID' and registered is None
    lower = Feature(registered, set(patterns), identifier=identifier)
    # Java's $ can also match before a final line terminator. Bound the entire URL at execution.
    subject = r'https?://[!-~]+' if lower.anchored else r'https?://.+'
    if entry in POLICY_RESULTS:
        subject = r'https://fixture\.invalid/' + ('resume' if entry == RESUME else 'chunks')
    result = document(
        lower, methods, provenance, origins, subject, plugin_id, '1.3', kind, method, features
    )
    if lower.used != lower.patterns:
        raise Rejected('unexpected_pattern')
    return result
