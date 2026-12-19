import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Base64;
import java.util.List;
import java.nio.charset.StandardCharsets;
import org.appwork.utils.Application;
import org.jdownloader.plugins.controller.LazyPlugin;
import org.jdownloader.plugins.controller.host.HostPluginController;
import org.jdownloader.plugins.controller.crawler.CrawlerPluginController;

public class Registry {
    private static String row(LazyPlugin<?> plugin, String[] sites) {
        String pattern = Base64.getEncoder().encodeToString(plugin.getPatternSource().getBytes(StandardCharsets.UTF_8));
        return String.join("\t", plugin.getClassName(), plugin.getDisplayName(),
                sites == null ? "" : String.join(",", sites), pattern, Long.toString(plugin.getVersion()));
    }

    public static void main(String[] args) {
        try {
            Application.setApplication(".jd_home");
            List<String> entries = new ArrayList<>();
            var hosts = HostPluginController.getInstance().list();
            var crawlers = CrawlerPluginController.getInstance().list();
            for (var plugin : hosts) entries.add(row(plugin, plugin.getSitesSupported()));
            for (var plugin : crawlers) entries.add(row(plugin, plugin.getSitesSupported()));
            if (hosts.isEmpty() || crawlers.isEmpty()) throw new IllegalStateException("missing registry");
            entries.sort(null);
            entries.add(0, "class\tname\tsites\tpattern64\tversion");
            Files.write(Path.of(args[0]), entries, StandardCharsets.UTF_8);
            System.out.printf("REGISTRY hosts=%d crawlers=%d%n", hosts.size(), crawlers.size());
            System.exit(0);
        } catch (Throwable e) {
            e.printStackTrace();
            System.exit(1);
        }
    }
}
