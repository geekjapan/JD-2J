import com.sun.source.tree.ClassTree;
import com.sun.source.tree.Tree;
import com.sun.source.util.JavacTask;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.TreeSet;
import javax.lang.model.element.Modifier;
import javax.tools.Diagnostic;
import javax.tools.DiagnosticCollector;
import javax.tools.JavaFileObject;
import javax.tools.ToolProvider;

class PluginCandidates {
    public static void main(String[] args) throws Exception {
        if (args.length != 1) throw new IllegalArgumentException("Expected JDownloader src directory");
        var root = Path.of(args[0]).toAbsolutePath().normalize();
        var markers = Map.of("jd.plugins.hoster", "HostPlugin", "jd.plugins.decrypter", "DecrypterPlugin");
        var paths = new ArrayList<Path>();
        for (var pkg : markers.keySet()) {
            try (var files = Files.list(root.resolve(pkg.replace('.', '/')))) {
                var sources = files.filter(p -> p.toString().endsWith(".java")).sorted().toList();
                if (sources.isEmpty()) throw new IllegalArgumentException("Empty package " + pkg);
                paths.addAll(sources);
            }
        }
        var compiler = ToolProvider.getSystemJavaCompiler();
        var diagnostics = new DiagnosticCollector<JavaFileObject>();
        var rows = new TreeSet<String>();
        try (var manager = compiler.getStandardFileManager(diagnostics, null, StandardCharsets.UTF_8)) {
            var parser = (JavacTask) compiler.getTask(null, manager, diagnostics,
                    List.of("-proc:none"), null, manager.getJavaFileObjectsFromPaths(paths));
            for (var unit : parser.parse()) {
                var pkg = String.valueOf(unit.getPackageName());
                var file = root.relativize(Path.of(unit.getSourceFile().toUri())).toString().replace('\\', '/');
                if (!markers.containsKey(pkg) || !file.startsWith(pkg.replace('.', '/') + "/"))
                    throw new IllegalArgumentException("Unexpected package in " + file);
                var marker = markers.get(pkg);
                for (var decl : unit.getTypeDecls()) {
                    if (decl.getKind() != Tree.Kind.CLASS) continue;
                    var type = (ClassTree) decl;
                    var mods = type.getModifiers();
                    boolean annotated = mods.getAnnotations().stream().map(a -> a.getAnnotationType().toString())
                            .anyMatch(name -> name.equals(marker) || name.equals("jd.plugins." + marker));
                    var status = mods.getFlags().contains(Modifier.ABSTRACT) ? "abstract"
                            : annotated ? "candidate" : "unmarked";
                    var name = pkg + "." + type.getSimpleName();
                    rows.add(String.join("\t", marker, status, name, file));
                }
            }
            for (var d : diagnostics.getDiagnostics()) {
                if (d.getKind() == Diagnostic.Kind.ERROR)
                    throw new IllegalArgumentException("Parse failed: " + d.getSource() + ":" + d.getLineNumber() + " " + d.getCode());
            }
        }
        System.out.print("kind\tstatus\tclass\tfile\n");
        rows.forEach(row -> System.out.print(row + "\n"));
    }
}
