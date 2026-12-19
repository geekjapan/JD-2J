import com.sun.source.tree.*;
import com.sun.source.util.*;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.MessageDigest;
import java.util.*;
import javax.lang.model.element.*;
import javax.tools.*;

// Attribute references to the enclosing source class, including static imports and nested types.
public final class Impact extends TreePathScanner<Void, Void> {
    private final Trees trees;
    private final SortedSet<String> dependencies = new TreeSet<>();
    private final MessageDigest digest;

    private Impact(Trees trees) throws Exception {
        this.trees = trees;
        digest = MessageDigest.getInstance("SHA-256");
    }

    private void add(String value) {
        if (!StandardCharsets.UTF_8.newEncoder().canEncode(value)) throw new IllegalArgumentException();
        byte[] bytes = value.getBytes(StandardCharsets.UTF_8);
        digest.update((bytes.length + ":").getBytes(StandardCharsets.US_ASCII));
        digest.update(bytes);
    }

    private void reference() {
        Element element = trees.getElement(getCurrentPath());
        TypeElement outer = null;
        for (Element parent = element; parent != null; parent = parent.getEnclosingElement())
            if (parent instanceof TypeElement type) {
                if (outer == null) add(type.getQualifiedName().toString());
                outer = type;
            }
        if (outer == null) return;
        String name = outer.getQualifiedName().toString();
        dependencies.add(name);
        add(name);
        add(element.toString());
        add(element.asType().toString());
    }

    @Override public Void visitIdentifier(IdentifierTree node, Void unused) {
        reference();
        return super.visitIdentifier(node, unused);
    }

    @Override public Void visitMemberSelect(MemberSelectTree node, Void unused) {
        reference();
        return super.visitMemberSelect(node, unused);
    }

    @Override public Void visitMemberReference(MemberReferenceTree node, Void unused) {
        reference();
        return super.visitMemberReference(node, unused);
    }

    @Override public Void visitLiteral(LiteralTree node, Void unused) {
        add(node.getKind().name());
        add(String.valueOf(node.getValue()));
        return super.visitLiteral(node, unused);
    }

    private static boolean pluginSource(String path) {
        return (path.startsWith("jd/plugins/") || path.startsWith("org/jdownloader/plugins/"))
                && !path.matches(".*/(ide|tests?)/.*");
    }

    public static void main(String[] args) throws Exception {
        Path root = Path.of(args[0]).toAbsolutePath();
        var compiler = ToolProvider.getSystemJavaCompiler();
        var diagnostics = new DiagnosticCollector<JavaFileObject>();
        try (var manager = compiler.getStandardFileManager(diagnostics, Locale.ROOT, StandardCharsets.UTF_8);
             var paths = Files.walk(root)) {
            var sources = paths.filter(p -> p.toString().endsWith(".java"))
                    .filter(p -> pluginSource(root.relativize(p).toString().replace('\\', '/')))
                    .sorted().toList();
            if (sources.isEmpty()) throw new IllegalArgumentException();
            var task = (JavacTask)compiler.getTask(null, manager, diagnostics,
                    List.of("-proc:none", "-implicit:none", "-classpath", args[1], "-sourcepath", args[2]),
                    null, manager.getJavaFileObjectsFromPaths(sources));
            List<CompilationUnitTree> units = new ArrayList<>();
            task.parse().forEach(units::add);
            task.analyze();
            if (units.size() != sources.size() || diagnostics.getDiagnostics().stream()
                    .anyMatch(d -> d.getKind() == Diagnostic.Kind.ERROR)) throw new IllegalArgumentException();
            var trees = Trees.instance(task);
            for (var unit : units) {
                String path = root.relativize(Path.of(unit.getSourceFile().toUri())).toString().replace('\\', '/');
                if (unit.getTypeDecls().isEmpty() || !unit.getPackageAnnotations().isEmpty())
                    throw new IllegalArgumentException();
                for (Tree type : unit.getTypeDecls()) {
                    var tree = TreePath.getPath(unit, type);
                    if (!(trees.getElement(tree) instanceof TypeElement owner)) throw new IllegalArgumentException();
                    var scan = new Impact(trees);
                    String name = owner.getQualifiedName().toString();
                    scan.add(name);
                    scan.add(type.toString());
                    scan.scan(tree, null);
                    scan.dependencies.remove(name);
                    System.out.println(name + "\t" + path + "\t" + HexFormat.of().formatHex(scan.digest.digest())
                            + "\t" + String.join(",", scan.dependencies));
                }
            }
        }
    }
}
