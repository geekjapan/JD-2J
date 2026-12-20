import com.sun.source.tree.*;
import com.sun.source.util.*;
import java.io.BufferedWriter;
import java.io.IOException;
import java.io.UncheckedIOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.*;
import javax.lang.model.element.*;
import javax.lang.model.type.TypeKind;
import javax.lang.model.util.ElementFilter;
import javax.lang.model.util.Types;
import javax.tools.*;

public final class Analyze extends TreePathScanner<Void, Void> {
    private final Trees trees;
    private final Types types;
    private final BufferedWriter edges;
    private final BufferedWriter nodes;
    private final CompilationUnitTree unit;
    private final String file;
    private String owner;
    private int branches;

    private Analyze(JavacTask task, CompilationUnitTree unit, Path root, BufferedWriter nodes, BufferedWriter edges) {
        trees = Trees.instance(task);
        types = task.getTypes();
        this.unit = unit;
        this.nodes = nodes;
        this.edges = edges;
        file = root.relativize(Path.of(unit.getSourceFile().toUri())).toString().replace('\\', '/');
    }

    private static void row(BufferedWriter writer, String... fields) {
        try {
            for (String field : fields) {
                if (field.indexOf('\t') >= 0 || field.indexOf('\n') >= 0 || field.indexOf('\r') >= 0)
                    throw new IllegalArgumentException("invalid TSV field");
            }
            writer.write(String.join("\t", fields) + "\n");
        } catch (IOException e) {
            throw new UncheckedIOException(e);
        }
    }

    private String position(Tree tree) {
        long offset = trees.getSourcePositions().getStartPosition(unit, tree);
        return file + ":" + unit.getLineMap().getLineNumber(offset) + ":" + unit.getLineMap().getColumnNumber(offset);
    }

    private void edge(String kind, String target, String method, TypeElement type) {
        edge(getCurrentPath().getLeaf(), kind, target, method, type);
    }

    private void edge(Tree at, String kind, String target, String method, TypeElement type) {
        if (owner != null && trees.getSourcePositions().getEndPosition(unit, at) >= 0)
            row(edges, owner, kind, target, method, position(at),
                    type == null ? "UNRESOLVED" : type.getKind().name());
    }

    private void parent(Tree clause, String kind) {
        var mirror = trees.getTypeMirror(new TreePath(getCurrentPath(), clause));
        if (mirror != null && mirror.getKind() == TypeKind.DECLARED && types.asElement(mirror) instanceof TypeElement t)
            edge(clause, kind, qualified(t), "", t);
        else edge(clause, "unresolved-" + kind, clause.toString(), "", null);
    }

    @Override public Void visitClass(ClassTree node, Void unused) {
        if (owner != null) return super.visitClass(node, unused);
        owner = unit.getPackageName() + "." + node.getSimpleName();
        branches = 0;
        if (node.getExtendsClause() != null) parent(node.getExtendsClause(), "extends");
        for (Tree clause : node.getImplementsClause())
            parent(clause, node.getKind() == Tree.Kind.INTERFACE ? "extends" : "implements");
        String registration = "none";
        for (var annotation : node.getModifiers().getAnnotations()) {
            String marker = annotation.getAnnotationType().toString();
            if (marker.matches("(jd\\.plugins\\.)?(HostPlugin|DecrypterPlugin)")) {
                registration = "dynamic";
                for (var arg : annotation.getArguments()) {
                    if (arg instanceof AssignmentTree a && a.getVariable().toString().equals("names")
                            && a.getExpression() instanceof NewArrayTree array && !array.getInitializers().isEmpty())
                        registration = "literal";
                }
            }
        }
        super.visitClass(node, unused);
        row(nodes, owner, file, registration, Integer.toString(branches), node.getKind().name(), position(node));
        owner = null;
        return null;
    }

    @Override public Void scan(Tree node, Void unused) {
        if (node != null) switch (node.getKind()) {
            case IF, CONDITIONAL_EXPRESSION, FOR_LOOP, ENHANCED_FOR_LOOP, WHILE_LOOP, DO_WHILE_LOOP,
                 CATCH, CASE -> branches++;
            default -> { }
        }
        return super.scan(node, unused);
    }

    private String qualified(TypeElement type) {
        String name = type.getQualifiedName().toString();
        if (type.getNestingKind() == NestingKind.LOCAL || type.getNestingKind() == NestingKind.ANONYMOUS) {
            var declaration = trees.getTree(type);
            if (declaration != null) return owner + ".local@" + position(declaration).substring(file.length() + 1);
        }
        return name.isEmpty() ? owner : name;
    }

    private void call(String kind) {
        var symbol = trees.getElement(getCurrentPath());
        if (!(symbol instanceof ExecutableElement method) || !(method.getEnclosingElement() instanceof TypeElement type)
                || type.asType().getKind() == TypeKind.ERROR || method.getReturnType().getKind() == TypeKind.ERROR
                || method.getParameters().stream().anyMatch(p -> p.asType().getKind() == TypeKind.ERROR)) {
            edge("unresolved-" + kind, "?", "", null);
            return;
        }
        String signature = method.getSimpleName().toString() + types.erasure(method.asType());
        edge(kind, qualified(type), signature, type);
    }

    @Override public Void visitMethodInvocation(MethodInvocationTree node, Void unused) {
        call("call");
        return super.visitMethodInvocation(node, unused);
    }

    @Override public Void visitNewClass(NewClassTree node, Void unused) {
        call("new");
        return super.visitNewClass(node, unused);
    }

    @Override public Void visitMemberReference(MemberReferenceTree node, Void unused) {
        call("reference");
        return super.visitMemberReference(node, unused);
    }

    private void reference() {
        if (owner == null) return;
        var symbol = trees.getElement(getCurrentPath());
        if (symbol instanceof TypeElement type && !type.getQualifiedName().isEmpty()) {
            boolean failed = type.asType().getKind() == TypeKind.ERROR;
            edge(failed ? "unresolved-type" : "type", qualified(type), "", failed ? null : type);
        }
    }

    @Override public Void visitIdentifier(IdentifierTree node, Void unused) {
        reference();
        return super.visitIdentifier(node, unused);
    }

    @Override public Void visitMemberSelect(MemberSelectTree node, Void unused) {
        reference();
        return super.visitMemberSelect(node, unused);
    }

    private void declarations() {
        for (var tree : unit.getTypeDecls()) {
            if (!(tree instanceof ClassTree type)) continue;
            String name = unit.getPackageName() + "." + type.getSimpleName();
            row(nodes, name, file, position(type));
            for (var member : type.getMembers()) {
                if (!(member instanceof MethodTree method) || method.getReturnType() == null) continue;
                var element = (ExecutableElement)trees.getElement(TreePath.getPath(unit, method));
                var flags = element.getModifiers();
                if (flags.contains(Modifier.STATIC)
                        || (!flags.contains(Modifier.PUBLIC) && !flags.contains(Modifier.PROTECTED))) continue;
                row(edges, name, method.getName().toString(), types.erasure(element.asType()).toString(),
                        position(method), method.getBody() == null ? "abstract" : "body");
            }
        }
    }

    private static void members(JavacTask task, Path out) throws IOException {
        var elements = task.getElements();
        var types = task.getTypes();
        var bases = List.of(elements.getTypeElement("jd.plugins.PluginForHost"),
                elements.getTypeElement("jd.plugins.PluginForDecrypt"));
        try (var file = Files.newBufferedWriter(out.resolve("members.tsv"))) {
            row(file, "class", "owner", "name", "signature", "contract", "implementation", "origin");
            for (String name : Files.readAllLines(out.resolve("owners.txt"))) {
                var type = elements.getTypeElement(name);
                var base = bases.stream().filter(b -> types.isSubtype(types.erasure(type.asType()),
                        types.erasure(b.asType()))).findFirst().orElseThrow();
                var contracts = ElementFilter.methodsIn(base.getEnclosedElements());
                for (var method : ElementFilter.methodsIn(elements.getAllMembers(type))) {
                    var flags = method.getModifiers();
                    var declaring = (TypeElement)method.getEnclosingElement();
                    String owner = declaring.getQualifiedName().toString();
                    if (flags.contains(Modifier.STATIC) || owner.equals("java.lang.Object")
                            || (!flags.contains(Modifier.PUBLIC) && !flags.contains(Modifier.PROTECTED))) continue;
                    String contract = "";
                    for (var slot : contracts) {
                        if (!method.getSimpleName().equals(slot.getSimpleName())) continue;
                        if (method.equals(slot) || elements.overrides(method, slot, type)) {
                            if (!contract.isEmpty()) throw new IOException("ambiguous contract");
                            contract = types.erasure(slot.asType()).toString();
                        }
                    }
                    row(file, name, owner, method.getSimpleName().toString(), types.erasure(method.asType()).toString(),
                            contract, flags.contains(Modifier.ABSTRACT) ? "abstract" : "body",
                            declaring.getKind().isInterface() ? "interface" : "class");
                }
            }
        }
    }

    public static void main(String[] args) throws IOException {
        Path root = Path.of(args[0]).toAbsolutePath().normalize();
        Path out = Path.of(args[1]);
        var inputs = new ArrayList<Path>();
        for (String dir : List.of("jd/plugins/hoster", "jd/plugins/decrypter", "org/jdownloader/plugins/components")) {
            Path path = root.resolve(dir);
            if (!Files.exists(path) && dir.startsWith("org/")) continue;
            try (var stream = Files.walk(path)) {
                inputs.addAll(stream.filter(p -> p.toString().endsWith(".java"))
                        .filter(p -> !dir.startsWith("org/") || !p.toString().replace('\\', '/')
                                .matches(".*/(ide|tests?)/.*")).sorted().toList());
            }
        }
        boolean entries = args.length == 4 && args[3].equals("entries");
        if (entries) {
            for (String base : List.of("Plugin", "PluginForHost", "PluginForDecrypt"))
                inputs.add(root.resolve("jd/plugins/" + base + ".java"));
        }
        var compiler = ToolProvider.getSystemJavaCompiler();
        var diagnostics = new DiagnosticCollector<JavaFileObject>();
        try (var manager = compiler.getStandardFileManager(diagnostics, Locale.ROOT, StandardCharsets.UTF_8);
             var nodes = Files.newBufferedWriter(out.resolve(entries ? "classes.tsv" : "nodes.tsv"));
             var edges = Files.newBufferedWriter(out.resolve(entries ? "methods.tsv" : "edges.tsv"));
             var errors = Files.newBufferedWriter(out.resolve("errors.tsv"))) {
            var task = (JavacTask) compiler.getTask(null, manager, diagnostics,
                    List.of("-proc:none", "-implicit:none", "-Xmaxerrs", "10000", "-classpath", args[2]),
                    null, manager.getJavaFileObjectsFromPaths(inputs));
            List<CompilationUnitTree> units = new ArrayList<>();
            task.parse().forEach(units::add);
            if (units.size() != inputs.size() || diagnostics.getDiagnostics().stream()
                    .anyMatch(d -> d.getKind() == Diagnostic.Kind.ERROR)) throw new IOException("syntax error");
            task.analyze();
            if (entries) {
                row(nodes, "class", "file", "position");
                row(edges, "class", "name", "signature", "position", "implementation");
            } else {
                row(nodes, "class", "file", "registration", "branches", "kind", "position");
                row(edges, "source", "kind", "target", "method", "position", "target_kind");
            }
            for (var unit : units) {
                var scan = new Analyze(task, unit, root, nodes, edges);
                if (entries) scan.declarations();
                else scan.scan(unit, null);
            }
            if (entries) members(task, out);
            row(errors, "file", "line", "code");
            for (var d : diagnostics.getDiagnostics()) if (d.getKind() == Diagnostic.Kind.ERROR)
                row(errors, d.getSource() == null ? "?" : root.relativize(Path.of(d.getSource().toUri())).toString(),
                        Long.toString(d.getLineNumber()), d.getCode());
        }
    }
}
