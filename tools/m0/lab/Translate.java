import com.sun.source.tree.*;
import com.sun.source.util.*;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.MessageDigest;
import java.util.*;
import java.util.regex.Pattern;
import java.util.regex.PatternSyntaxException;
import java.util.stream.Collectors;
import javax.lang.model.element.*;
import javax.lang.model.type.TypeKind;
import javax.lang.model.util.Types;
import javax.tools.*;

public final class Translate {
    private final boolean typed = Boolean.getBoolean("jd2j.typed");
    private final boolean features = typed && Boolean.getBoolean("jd2j.features");
    private final SortedSet<String> dependencies = new TreeSet<>();
    private final Trees trees;
    private final Types types;
    private final javax.lang.model.util.Elements elements;
    private final CompilationUnitTree unit;

    private Translate(JavacTask task, CompilationUnitTree unit) {
        trees = Trees.instance(task);
        types = task.getTypes();
        elements = task.getElements();
        this.unit = unit;
    }

    private static String json(Object value) {
        if (value instanceof List<?> list)
            return list.stream().map(Translate::json).collect(Collectors.joining(",", "[", "]"));
        if (value == null || value instanceof Number || value instanceof Boolean) return String.valueOf(value);
        StringBuilder text = new StringBuilder("\"");
        for (char c : value.toString().toCharArray()) {
            if (c == '"' || c == '\\' || c < 32 || Character.isSurrogate(c)) text.append(String.format("\\u%04x", (int)c));
            else text.append(c);
        }
        return text.append('"').toString();
    }

    private String position(Tree tree) {
        long offset = trees.getSourcePositions().getStartPosition(unit, tree);
        if (offset < 0) throw new IllegalArgumentException("missing source position");
        return unit.getLineMap().getLineNumber(offset) + ":" + unit.getLineMap().getColumnNumber(offset);
    }

    private static final class Rejection extends RuntimeException {
        private static final long serialVersionUID = 1L;
        Rejection(String reason) { super(reason); }
    }

    private Rejection reject(Tree tree, String reason) {
        return new Rejection(reason + " at " + position(tree));
    }

    private Object compiledPattern(TreePath use, VariableElement field) {
        Tree ref = use.getLeaf();
        var method = trees.getScope(use).getEnclosingMethod();
        var declaration = trees.getPath(field);
        if (method == null || !method.getSimpleName().contentEquals("getFID")
                || !field.getEnclosingElement().equals(method.getEnclosingElement())
                || !field.getModifiers().containsAll(Set.of(Modifier.PRIVATE, Modifier.STATIC, Modifier.FINAL))
                || declaration == null || declaration.getCompilationUnit() != unit
                || !(declaration.getLeaf() instanceof VariableTree variable)
                || !(variable.getInitializer() instanceof MethodInvocationTree call)
                || !(call.getMethodSelect() instanceof MemberSelectTree select)
                || !select.getIdentifier().contentEquals("compile") || !patternQualifier(select)
                || !(call.getArguments().getFirst() instanceof LiteralTree literal)
                || !(literal.getValue() instanceof String pattern))
            throw reject(ref, "unsupported field");
        var args = call.getArguments();
        if (args.size() != 1 && !(args.size() == 2 && args.getLast() instanceof MemberSelectTree flag
                && flag.getIdentifier().contentEquals("CASE_INSENSITIVE") && patternQualifier(flag)))
            throw reject(ref, "semantic mismatch: regex");
        if (!StandardCharsets.UTF_8.newEncoder().canEncode(pattern))
            throw reject(ref, "semantic mismatch: unpaired surrogate");
        int flags = args.size() == 1 ? 0 : Pattern.CASE_INSENSITIVE;
        validatePattern(ref, pattern, flags);
        dependencies.add(field.getEnclosingElement() + "." + field.getSimpleName());
        dependencies.add(signature(TreePath.getPath(unit, call)));
        return List.of("COMPILED_PATTERN", position(ref), "java.util.regex.Pattern", pattern, flags);
    }

    private void validatePattern(Tree ref, String pattern, int flags) {
        if (pattern.length() > 1024) throw reject(ref, "semantic mismatch: regex");
        try {
            // A malformed Java expression can be valid literal text in RE2.
            Pattern.compile(pattern, flags);
        } catch (PatternSyntaxException invalid) {
            throw reject(ref, "semantic mismatch: regex");
        }
    }

    private boolean patternQualifier(MemberSelectTree node) {
        var owner = trees.getElement(TreePath.getPath(unit, node.getExpression()));
        return owner instanceof TypeElement type && type.getQualifiedName().contentEquals("java.util.regex.Pattern");
    }

    private String signature(TreePath path) {
        if (!(trees.getElement(path) instanceof ExecutableElement e))
            throw reject(path.getLeaf(), "unresolved dependency");
        return e.getEnclosingElement() + "." + e.getSimpleName() + types.erasure(e.asType());
    }

    private String operation(TreePath path) {
        Tree tree = path.getLeaf();
        String signature = signature(path);
        if (typed) dependencies.add(signature);
        if (features) {
            String name = switch (signature) {
                case "java.lang.String.matches(java.lang.String)boolean" -> "matches";
                case "java.lang.String.trim()java.lang.String" -> "trim";
                case "jd.plugins.DownloadLink.getPluginPatternMatcher()java.lang.String" -> "matcher";
                case "jd.plugins.PluginForHost.getSupportedLinks()java.util.regex.Pattern",
                        "jd.plugins.PluginForDecrypt.getSupportedLinks()java.util.regex.Pattern" -> "registered";
                case "org.appwork.utils.Regex.<init>(java.lang.String,java.util.regex.Pattern)void",
                        "jd.parser.Regex.<init>(java.lang.Object,java.util.regex.Pattern)void" -> "registeredRegex";
                case "jd.parser.Regex.<init>(java.lang.String,java.lang.String)void" -> "textRegex";
                case "org.appwork.utils.Regex.getMatch(int)java.lang.String" -> "capture";
                case "jd.http.Browser.getRegex(java.lang.String)jd.parser.Regex" -> "pageRegex";
                case "jd.http.Browser.containsHTML(java.lang.String)boolean" -> "containsHTML";
                default -> null;
            };
            if (name != null) return name;
        }
        return switch (signature) {
            case "jd.plugins.DownloadLink.getDownloadURL()java.lang.String" -> "url";
            case "jd.plugins.DownloadLink.setUrlDownload(java.lang.String)void" -> "normalize";
            case "java.lang.String.replace(java.lang.CharSequence,java.lang.CharSequence)java.lang.String" -> "replace";
            case "jd.plugins.PluginForHost.setBrowserExclusive()void" -> "exclusive";
            case "jd.config.Property.getStringProperty(java.lang.String,java.lang.String)java.lang.String" -> "string";
            case "jd.config.Property.getLongProperty(java.lang.String,long)long" -> "long";
            case "jd.plugins.DownloadLink.getFinalFileName()java.lang.String" -> "filename";
            case "jd.plugins.DownloadLink.setFinalFileName(java.lang.String)void" -> "setFilename";
            case "jd.plugins.DownloadLink.getVerifiedFileSize()long" -> "size";
            case "jd.plugins.DownloadLink.setVerifiedFileSize(long)void" -> "setSize";
            case "jd.http.Browser.setFollowRedirects(boolean)void" -> "redirects";
            case "jd.plugins.PluginForDecrypt.createNewBrowserInstance()jd.http.Browser" -> "browser";
            case "java.util.ArrayList.<init>()void" -> "list";
            case "jd.http.Browser.getPage(java.lang.String)java.lang.String" -> "get";
            case "jd.plugins.CryptedLink.getCryptedUrl()java.lang.String" -> "input";
            case "jd.http.Browser.getRequest()jd.http.Request" -> "request";
            case "jd.http.Browser.getHttpConnection()jd.http.URLConnectionAdapter",
                    "jd.http.Request.getHttpConnection()jd.http.URLConnectionAdapter" -> "connection";
            case "org.appwork.utils.net.httpconnection.HTTPConnection.getResponseCode()int" -> "code";
            case "jd.http.Browser.getRedirectLocation()java.lang.String" -> "location";
            case "java.util.ArrayList.add(java.lang.Object)boolean" -> "add";
            case "jd.plugins.PluginForDecrypt.createDownloadlink(java.lang.String)jd.plugins.DownloadLink" -> "link";
            case "jd.plugins.PluginException.<init>(int)void",
                    "jd.plugins.PluginException.<init>(int,java.lang.String,long)void" -> "exception";
            default -> {
                if (signature.matches("java\\.lang\\.String\\.(replaceAll|replaceFirst|matches|split)\\(.*")
                        || signature.startsWith("java.util.regex."))
                    throw reject(tree, "semantic mismatch: regex");
                throw reject(tree, "unsupported API");
            }
        };
    }

    // The offline observer supplies only a category. Never lower an Account object or a link read.
    private final class AccountPolicy {
        private static final String CATEGORY = "jd.plugins.Account.AccountType";
        private final Element account;
        private final Tree.Kind resultKind;
        private Element local;

        AccountPolicy(MethodTree method) {
            var entry = (ExecutableElement) element(method);
            boolean chunks = method.getName().contentEquals("getMaxChunks");
            String signature = chunks ? "(jd.plugins.Account)int" : "(jd.plugins.DownloadLink,jd.plugins.Account)boolean";
            if (!entry.asType().toString().equals(signature) || entry.getModifiers().contains(Modifier.STATIC))
                throw reject(method, "unsupported method modifiers");
            resultKind = chunks ? Tree.Kind.INT_LITERAL : Tree.Kind.BOOLEAN_LITERAL;
            account = entry.getParameters().getLast();
        }

        private Element element(Tree tree) {
            return trees.getElement(TreePath.getPath(unit, tree));
        }

        private boolean present(ExpressionTree test) {
            return test instanceof BinaryTree b && b.getKind() == Tree.Kind.NOT_EQUAL_TO
                    && b.getLeftOperand() instanceof IdentifierTree && account.equals(element(b.getLeftOperand()))
                    && b.getRightOperand().getKind() == Tree.Kind.NULL_LITERAL;
        }

        private void checkCall(MethodInvocationTree call, String expected) {
            // Erasure hides inferred type parameters. Java also allows static calls through instances.
            if (!call.getTypeArguments().isEmpty() || !(element(call) instanceof ExecutableElement target)
                    || target.getModifiers().contains(Modifier.STATIC) || !target.getTypeParameters().isEmpty()
                    || !expected.equals(target.getEnclosingElement() + "." + target.getSimpleName() + target.asType()))
                throw reject(call, "unsupported API");
            dependencies.add(expected);
        }

        private void getter(ExpressionTree tree) {
            if (!(tree instanceof MethodInvocationTree call)
                    || !(call.getMethodSelect() instanceof MemberSelectTree select)
                    || !(select.getExpression() instanceof IdentifierTree id) || !account.equals(element(id)))
                throw reject(tree, "unsupported API");
            checkCall(call, "jd.plugins.Account.getType()" + CATEGORY);
        }

        private Object condition(ExpressionTree tree) {
            if (tree instanceof ParenthesizedTree p) return condition(p.getExpression());
            if (tree instanceof BinaryTree or && or.getKind() == Tree.Kind.CONDITIONAL_OR)
                return List.of("CONDITIONAL_OR", position(tree), "boolean",
                        condition(or.getLeftOperand()), condition(or.getRightOperand()));
            ExpressionTree constant;
            if (local == null && tree instanceof BinaryTree and && and.getKind() == Tree.Kind.CONDITIONAL_AND
                    && present(and.getLeftOperand()) && and.getRightOperand() instanceof BinaryTree eq
                    && eq.getKind() == Tree.Kind.EQUAL_TO) {
                getter(eq.getLeftOperand());
                constant = eq.getRightOperand();
            } else if (local != null && tree instanceof MethodInvocationTree call
                    && call.getMethodSelect() instanceof MemberSelectTree select
                    && call.getArguments().size() == 1 && call.getArguments().getFirst() instanceof IdentifierTree id
                    && local.equals(element(id))) {
                checkCall(call, "java.lang.Enum.equals(java.lang.Object)boolean");
                constant = select.getExpression();
            } else {
                throw reject(tree, "unsupported syntax");
            }
            var value = element(constant);
            if (!(constant instanceof MemberSelectTree field) || value == null
                    || value.getKind() != ElementKind.ENUM_CONSTANT
                    || !value.getEnclosingElement().toString().equals(CATEGORY)
                    || !value.getEnclosingElement().equals(element(field.getExpression()))
                    || !Set.of("FREE", "PREMIUM", "LIFETIME").contains(value.getSimpleName().toString()))
                throw reject(constant, "unsupported constant");
            dependencies.add(CATEGORY + "." + value.getSimpleName());
            return List.of("ACCOUNT_IS", position(tree), "boolean", value.getSimpleName().toString(), local != null);
        }

        private Object branch(StatementTree statement) {
            if (statement instanceof BlockTree block && block.getStatements().size() == 1)
                return branch(block.getStatements().getFirst());
            if (statement instanceof IfTree test && test.getElseStatement() != null)
                return List.of("IF", position(test), "", condition(test.getCondition()),
                        branch(test.getThenStatement()), branch(test.getElseStatement()));
            if (statement instanceof ReturnTree ret && ret.getExpression() instanceof LiteralTree literal
                    && literal.getKind() == resultKind)
                return lower(TreePath.getPath(unit, ret).getParentPath(), ret);
            throw reject(statement, "unsupported syntax");
        }

        Object body(BlockTree body) {
            var statements = body.getStatements();
            if (statements.size() == 2 && statements.getFirst() instanceof VariableTree var
                    && var.getInitializer() instanceof ConditionalExpressionTree test && present(test.getCondition())
                    && test.getFalseExpression().getKind() == Tree.Kind.NULL_LITERAL) {
                getter(test.getTrueExpression());
                local = element(var);
                if (local == null || !local.asType().toString().equals(CATEGORY))
                    throw reject(var, "unsupported syntax");
            } else if (statements.size() != 1) {
                throw reject(body, "unsupported syntax");
            }
            if (!(statements.getLast() instanceof IfTree)) throw reject(body, "unsupported syntax");
            return List.of("BLOCK", position(body), "", branch(statements.getLast()));
        }
    }

    private Object lower(TreePath parent, Tree tree) {
        if (tree == null) return null;
        TreePath path = new TreePath(parent, tree);
        var mirror = trees.getTypeMirror(path);
        if (mirror != null && mirror.getKind() == TypeKind.ERROR) throw reject(tree, "unresolved type");
        List<Object> node = new ArrayList<>(List.of(tree.getKind().name(), position(tree),
                mirror == null ? "" : mirror.toString()));
        switch (tree) {
            case BlockTree block -> block.getStatements().forEach(s -> node.add(lower(path, s)));
            case VariableTree v -> {
                if (v.getInitializer() == null) throw reject(tree, "unsupported syntax: uninitialized local");
                node.add(v.getName().toString());
                node.add(lower(path, v.getInitializer()));
            }
            case IfTree test -> {
                node.add(lower(path, test.getCondition()));
                node.add(lower(path, test.getThenStatement()));
                node.add(lower(path, test.getElseStatement()));
            }
            case ExpressionStatementTree expr -> { return lower(path, expr.getExpression()); }
            case ParenthesizedTree expr -> { return lower(path, expr.getExpression()); }
            case ReturnTree r -> node.add(lower(path, r.getExpression()));
            case ThrowTree t -> node.add(lower(path, t.getExpression()));
            case AssignmentTree a -> {
                var target = trees.getElement(new TreePath(path, a.getVariable()));
                if (features && parent.getLeaf() instanceof ExpressionStatementTree
                        && a.getVariable() instanceof IdentifierTree && target != null
                        && target.getKind() == ElementKind.LOCAL_VARIABLE
                        && target.getEnclosingElement().getSimpleName().contentEquals("getFID")
                        && target.asType().toString().equals("java.lang.String")
                        && trees.getTypeMirror(new TreePath(path, a.getExpression())).toString().equals("java.lang.String")) {
                    node.set(0, "LOCAL_ASSIGNMENT");
                    node.add(lower(path, a.getVariable()));
                    node.add(lower(path, a.getExpression()));
                    break;
                }
                if (!(parent.getLeaf() instanceof ExpressionStatementTree)
                        || !(a.getVariable() instanceof IdentifierTree)
                        || target == null || target.getKind() != ElementKind.FIELD
                        || !target.getEnclosingElement().toString().equals("jd.plugins.hoster.HightailCom")
                        || !target.getSimpleName().contentEquals("dllink")
                        || !target.asType().toString().equals("java.lang.String"))
                    throw reject(tree, "unsupported assignment");
                node.add(lower(path, a.getExpression()));
            }
            case BinaryTree b -> {
                var lhs = trees.getTypeMirror(new TreePath(path, b.getLeftOperand()));
                var rhs = trees.getTypeMirror(new TreePath(path, b.getRightOperand()));
                boolean nullTest = lhs.getKind() == TypeKind.NULL || rhs.getKind() == TypeKind.NULL;
                var comparable = Set.of(TypeKind.INT, TypeKind.LONG, TypeKind.BOOLEAN);
                if (tree.getKind() == Tree.Kind.EQUAL_TO && !nullTest
                        && !(comparable.contains(lhs.getKind()) && comparable.contains(rhs.getKind())))
                    throw reject(tree, "semantic mismatch: equality");
                if (tree.getKind() == Tree.Kind.PLUS && !(lhs.toString().equals("java.lang.String")
                        && rhs.toString().equals("java.lang.String")))
                    throw reject(tree, "semantic mismatch: string concatenation");
                if (tree.getKind() == Tree.Kind.MULTIPLY
                        && !(Set.of(TypeKind.INT, TypeKind.LONG).contains(lhs.getKind())
                        && Set.of(TypeKind.INT, TypeKind.LONG).contains(rhs.getKind())))
                    throw reject(tree, "semantic mismatch: multiplication");
                boolean identifierTest = features && tree.getKind() == Tree.Kind.NOT_EQUAL_TO && nullTest
                        && (lhs.toString().equals("java.lang.String") || rhs.toString().equals("java.lang.String"))
                        && trees.getScope(path).getEnclosingMethod().getSimpleName().contentEquals("getFID");
                if (!identifierTest
                        && !Set.of(Tree.Kind.PLUS, Tree.Kind.MULTIPLY, Tree.Kind.CONDITIONAL_OR, Tree.Kind.EQUAL_TO).contains(tree.getKind()))
                    throw reject(tree, "unsupported operator");
                node.add(lower(path, b.getLeftOperand()));
                node.add(lower(path, b.getRightOperand()));
            }
            case NewClassTree c -> {
                if (c.getClassBody() != null || c.getEnclosingExpression() != null)
                    throw reject(tree, "unsupported class");
                String op = operation(path);
                node.add(op);
                c.getArguments().forEach(a -> node.add(lower(path, a)));
                if (op.equals("textRegex") && node.getLast() instanceof List<?> pattern
                        && pattern.getFirst().equals("STRING_LITERAL"))
                    validatePattern(tree, (String)pattern.getLast(), Pattern.CASE_INSENSITIVE | Pattern.DOTALL);
            }
            case MethodInvocationTree call -> {
                String op = operation(path);
                if (op.equals("string") || op.equals("long")) {
                    if (!(call.getMethodSelect() instanceof MemberSelectTree member))
                        throw reject(tree, "unsupported property receiver");
                    var receiver = trees.getElement(new TreePath(new TreePath(path, member), member.getExpression()));
                    if (receiver == null || receiver.getKind() != ElementKind.PARAMETER
                            || !receiver.asType().toString().equals("jd.plugins.DownloadLink")
                            || !(receiver.getEnclosingElement() instanceof ExecutableElement method)
                            || !method.getParameters().getFirst().equals(receiver))
                        throw reject(tree, "unsupported property receiver");
                }
                if (op.equals("replace") && (!(call.getArguments().getFirst() instanceof LiteralTree literal)
                        || !(literal.getValue() instanceof String text) || text.isEmpty()))
                    throw reject(tree, "semantic mismatch: replace needle");
                if (op.equals("replace") && (!(call.getArguments().getLast() instanceof LiteralTree replacement)
                        || !(replacement.getValue() instanceof String)))
                    throw reject(tree, "semantic mismatch: replacement");
                node.add(op);
                if (call.getMethodSelect() instanceof MemberSelectTree sel)
                    node.add(lower(new TreePath(path, sel), sel.getExpression()));
                else node.add(null);
                call.getArguments().forEach(a -> node.add(lower(path, a)));
            }
            case IdentifierTree id -> {
                var symbol = trees.getElement(path);
                if (features && symbol instanceof VariableElement field && field.getKind() == ElementKind.FIELD
                        && field.asType().toString().equals("java.util.regex.Pattern"))
                    return compiledPattern(path, field);
                if (features && symbol instanceof VariableElement v && v.getKind() == ElementKind.FIELD
                        && v.getModifiers().contains(Modifier.STATIC) && v.getConstantValue() instanceof String text
                        && trees.getPath(v) != null && trees.getPath(v).getCompilationUnit() == unit) {
                    if (!StandardCharsets.UTF_8.newEncoder().canEncode(text))
                        throw reject(tree, "semantic mismatch: unpaired surrogate");
                    dependencies.add(v.getEnclosingElement() + "." + v.getSimpleName());
                    return List.of("STRING_LITERAL", position(tree), "java.lang.String", text);
                }
                boolean browser = symbol.getKind() == ElementKind.FIELD && id.getName().contentEquals("br")
                        && symbol.getEnclosingElement().toString().equals("jd.plugins.Plugin")
                        && symbol.asType().toString().equals("jd.http.Browser");
                if (!Set.of(ElementKind.PARAMETER, ElementKind.LOCAL_VARIABLE).contains(symbol.getKind())
                        && !browser && !Set.of("this", "super").contains(id.getName().toString()))
                    throw reject(tree, "unsupported field");
                node.add(id.getName().toString());
            }
            case MemberSelectTree field -> {
                var e = trees.getElement(path);
                var qualifier = trees.getElement(new TreePath(path, field.getExpression()));
                if (!(qualifier instanceof TypeElement) || e == null || !e.getModifiers().contains(Modifier.STATIC)
                        || !qualifier.equals(e.getEnclosingElement()))
                    throw reject(field, "unsupported constant qualifier");
                if (features && e instanceof VariableElement variable
                        && variable.asType().toString().equals("java.util.regex.Pattern"))
                    return compiledPattern(path, variable);
                if (typed && System.getProperty("jd2j.sources") != null && e instanceof VariableElement constant
                        && constant.getConstantValue() instanceof String value
                        && trees.getPath(constant) != null) {
                    if (!StandardCharsets.UTF_8.newEncoder().canEncode(value))
                        throw reject(field, "semantic mismatch: unpaired surrogate");
                    dependencies.add(e.getEnclosingElement() + "." + e.getSimpleName());
                    return List.of("STRING_LITERAL", position(tree), "java.lang.String", value);
                }
                node.add(switch (e.getEnclosingElement() + "." + e.getSimpleName()) {
                    case "jd.plugins.LinkStatus.ERROR_TEMPORARILY_UNAVAILABLE" -> "temporary";
                    case "jd.plugins.LinkStatus.ERROR_FILE_NOT_FOUND" -> "not-found";
                    case "jd.plugins.LinkStatus.ERROR_PLUGIN_DEFECT" -> {
                        if (!features) throw reject(field, "unsupported constant");
                        yield "defect";
                    }
                    case "jd.plugins.DownloadLink.AvailableStatus.TRUE" -> "TRUE";
                    default -> throw reject(field, "unsupported constant");
                });
            }
            case LiteralTree literal -> {
                if (literal.getValue() instanceof String text && !StandardCharsets.UTF_8.newEncoder().canEncode(text))
                    throw reject(tree, "semantic mismatch: unpaired surrogate");
                if (!Set.of(Tree.Kind.STRING_LITERAL, Tree.Kind.NULL_LITERAL, Tree.Kind.BOOLEAN_LITERAL,
                        Tree.Kind.INT_LITERAL, Tree.Kind.LONG_LITERAL).contains(tree.getKind()))
                    throw reject(tree, "unsupported literal");
                node.add(literal.getValue());
            }
            default -> throw reject(tree, "unsupported syntax " + tree.getKind());
        }
        return node;
    }

    private String selection(MethodTree method) {
        var element = trees.getElement(TreePath.getPath(unit, method));
        return position(method) + "|" + types.erasure(element.asType());
    }

    private void checkReceiver(String receiver, MethodTree method) {
        var child = elements.getTypeElement(receiver);
        var entry = (ExecutableElement) trees.getElement(TreePath.getPath(unit, method));
        if (!features || System.getProperty("jd2j.entry") == null || child == null
                || !child.getModifiers().contains(Modifier.PUBLIC) || child.getModifiers().contains(Modifier.ABSTRACT)
                || !types.isSameType(child.getSuperclass(), entry.getEnclosingElement().asType())
                || !entry.getModifiers().equals(Set.of(Modifier.PROTECTED))
                || !entry.asType().toString().equals("(jd.http.Browser)java.lang.String")
                || child.getEnclosedElements().stream().anyMatch(e -> e.getSimpleName().equals(entry.getSimpleName())))
            throw reject(method, "unsupported method selection");
    }

    private List<Object> methods(String owner, List<String> names) {
        var output = new ArrayList<Object>();
        String selected = System.getProperty("jd2j.entry");
        if (selected != null && (!features || names.size() != 1)) throw new IllegalArgumentException();
        for (Tree declaration : unit.getTypeDecls()) {
            if (!(declaration instanceof ClassTree type)
                    || !(unit.getPackageName() + "." + type.getSimpleName()).equals(owner)) continue;
            for (String name : names) {
                var matches = type.getMembers().stream().filter(t -> t instanceof MethodTree m
                        && m.getName().contentEquals(name)
                        && (selected == null || selected.equals(selection(m)))).toList();
                if (selected != null && matches.size() != 1) throw new IllegalArgumentException();
                if (matches.size() != 1) throw reject(type, "unsupported method selection");
                var method = (MethodTree)matches.getFirst();
                if (selected != null) System.err.println("JD2J_ENTRY " + selection(method));
                String receiver = System.getProperty("jd2j.receiver");
                if (receiver != null) checkReceiver(receiver, method);
                if (method.getBody() == null) throw reject(method, "unsupported syntax: no method body");
                var params = method.getParameters().stream().map(p -> p.getName().toString()).toList();
                var path = TreePath.getPath(unit, method);
                dependencies.clear();
                boolean policy = name.equals("isResumeable") || name.equals("getMaxChunks");
                Object body = features && policy && selected == null
                        ? new AccountPolicy(method).body(method.getBody()) : lower(path, method.getBody());
                if (typed) {
                    var executable = (ExecutableElement) trees.getElement(path);
                    if (executable.getModifiers().contains(Modifier.SYNCHRONIZED) || executable.isVarArgs()
                            || !executable.getTypeParameters().isEmpty())
                        throw reject(method, "unsupported method modifiers");
                    output.add(List.of(name, params, body, position(method), types.erasure(executable.asType()).toString(),
                            new ArrayList<>(dependencies)));
                } else {
                    output.add(List.of(name, params, body));
                }
            }
        }
        if (output.isEmpty()) throw new IllegalArgumentException("missing owner");
        return output;
    }

    private static void check(DiagnosticCollector<JavaFileObject> diagnostics, boolean parsing) {
        for (var d : diagnostics.getDiagnostics()) {
            if (d.getKind() != Diagnostic.Kind.ERROR) continue;
            String code = d.getCode();
            boolean missing = code.startsWith("compiler.err.cant.resolve") || code.equals("compiler.err.doesnt.exist")
                    || code.equals("compiler.err.cant.access") || code.equals("compiler.err.class.file.not.found");
            String reason = parsing ? "unsupported syntax" : (missing ? "unresolved input" : "semantic mismatch");
            if (d.getLineNumber() > 0 && d.getColumnNumber() > 0)
                reason += " at " + d.getLineNumber() + ":" + d.getColumnNumber();
            throw new Rejection(reason);
        }
    }

    public static void main(String[] args) {
        try {
            translate(args);
        } catch (Rejection failure) {
            System.err.println("JD2J_REJECT " + failure.getMessage());
            System.exit(2);
        } catch (Exception failure) {
            System.err.println("manual review");
            System.exit(1);
        }
    }

    private static void translate(String[] args) throws Exception {
        Path file = Path.of(args[0]);
        var compiler = ToolProvider.getSystemJavaCompiler();
        var diagnostics = new DiagnosticCollector<JavaFileObject>();
        try (var manager = compiler.getStandardFileManager(diagnostics, Locale.ROOT, StandardCharsets.UTF_8)) {
            var options = new ArrayList<>(List.of("-proc:none", "-implicit:none", "-classpath", args[1]));
            String sources = System.getProperty("jd2j.sources");
            if (sources != null) options.addAll(List.of("-sourcepath", sources, "-Xprefer:source"));
            var task = (JavacTask) compiler.getTask(null, manager, diagnostics,
                    options, null,
                    manager.getJavaFileObjectsFromPaths(List.of(file)));
            var unit = task.parse().iterator().next();
            check(diagnostics, true);
            task.analyze();
            check(diagnostics, false);
            var methods = new Translate(task, unit).methods(args[3], Arrays.asList(args).subList(4, args.length));
            String digest = HexFormat.of().formatHex(MessageDigest.getInstance("SHA-256").digest(Files.readAllBytes(file)));
            String format = Boolean.getBoolean("jd2j.typed")
                    ? (Boolean.getBoolean("jd2j.features") ? "features/1" : "typed/1") : "m0.1";
            String result = json(List.of(format, args[2], args[3], digest, methods));
            System.out.write((result + "\n").getBytes(StandardCharsets.UTF_8));
            if (System.out.checkError()) throw new java.io.IOException("output failure");
        }
    }
}
