import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.lang.reflect.InvocationTargetException;
import java.nio.charset.StandardCharsets;
import java.util.Base64;
import java.util.HashMap;
import java.util.Map;
import java.util.regex.Pattern;
import jd.http.Browser;
import jd.plugins.Account;
import jd.plugins.CryptedLink;
import jd.plugins.DownloadLink;
import jd.plugins.LinkStatus;
import jd.plugins.Plugin;
import jd.plugins.PluginException;
import jd.plugins.PluginForDecrypt;
import jd.plugins.PluginForHost;
import org.appwork.storage.JSonStorage;
import org.appwork.utils.Application;
import org.jdownloader.plugins.controller.PluginClassLoader;
import org.jdownloader.plugins.controller.crawler.CrawlerPluginController;
import org.jdownloader.plugins.controller.host.HostPluginController;

public final class FeatureProbe {
    private static Object call(Plugin plugin, String name, Class<?>[] types, Object... values) throws Exception {
        var method = plugin.getClass().getDeclaredMethod(name, types);
        method.setAccessible(true);
        try {
            return method.invoke(plugin, values);
        } catch (InvocationTargetException failure) {
            if (failure.getCause() instanceof PluginException error) throw error;
            throw failure;
        }
    }

    private static Map<String, Object> observe(String[] fields, int port) throws Exception {
        String owner = fields[0], method = fields[1], url = fields[2];
        String registered = new String(Base64.getDecoder().decode(fields[6]), StandardCharsets.UTF_8);
        if ((fields.length == 9) != method.equals("pageCapture")) throw new IllegalArgumentException();
        var loader = PluginClassLoader.getInstance().getChild();
        loader.setCreateDummyLibs(false);
        Plugin plugin;
        if (owner.startsWith("jd.plugins.hoster.")) {
            plugin = HostPluginController.getInstance().list().stream()
                    .filter(p -> owner.equals(p.getClassName()))
                    .filter(p -> registered.isEmpty() || registered.equals(p.getPatternSource()))
                    .findFirst().orElseThrow().newInstance(loader, false);
        } else {
            plugin = CrawlerPluginController.getInstance().list().stream()
                    .filter(p -> owner.equals(p.getClassName()))
                    .filter(p -> registered.isEmpty() || registered.equals(p.getPatternSource()))
                    .findFirst().orElseThrow().newInstance(loader, false);
        }
        if (!owner.equals(plugin.getClass().getName())) throw new IllegalStateException("loader mismatch");
        var browser = new Browser();
        browser.setFollowRedirects(false);
        plugin.setBrowser(browser);
        var record = new HashMap<String, Object>();
        Object value;
        switch (method) {
            case "pageCapture" -> {
                var child = plugin.getClass();
                var parent = child.getSuperclass();
                if (!(plugin instanceof PluginForDecrypt) || !parent.getName().equals(fields[7])
                        || !registered.isEmpty() || !url.equals("https://fixture.invalid/page")
                        || fields[3] != null || fields[4] != null || fields[5] != null
                        || java.util.Arrays.stream(child.getDeclaredMethods()).anyMatch(m -> m.getName().equals(fields[8])))
                    throw new IllegalArgumentException("unexpected receiver");
                var target = parent.getDeclaredMethod(fields[8], Browser.class);
                if (target.getModifiers() != java.lang.reflect.Modifier.PROTECTED || target.getReturnType() != String.class)
                    throw new IllegalArgumentException("unexpected declaration");
                target.setAccessible(true);
                browser.getPage("http://127.0.0.1:" + port + "/page");
                value = target.invoke(plugin, browser);
            }
            case "isSelfhosted", "isOffline" -> {
                if (method.equals("isOffline")) browser.addAllowedResponseCodes(403, 404, 410, 502);
                else browser.addAllowedResponseCodes(404);
                browser.getPage("http://127.0.0.1:" + port + "/page");
                value = call(plugin, method, new Class<?>[]{Browser.class}, browser);
            }
            case "isResumeable", "getMaxChunks" -> {
                boolean chunks = method.equals("getMaxChunks");
                String target = chunks ? "https://fixture.invalid/chunks" : "https://fixture.invalid/resume";
                if (!url.equals(target) || fields[4] != null || fields[5] != null
                        || !registered.isEmpty()) throw new IllegalArgumentException();
                Account account = null;
                switch (fields[3]) {
                    case "GUEST" -> {}
                    case "FREE", "PREMIUM", "LIFETIME" -> {
                        var type = Account.AccountType.valueOf(fields[3]);
                        account = new Account("", "");
                        account.setType(type);
                        if (account.getType() != type) throw new IllegalStateException();
                    }
                    default -> throw new IllegalArgumentException();
                }
                var host = (PluginForHost) plugin;
                if (chunks) {
                    value = call(host, method, new Class<?>[]{Account.class}, account);
                    if (!(value instanceof Integer)) throw new IllegalStateException();
                    record.put("scalar", Map.of("kind", "i32", "value", value.toString()));
                    return record;
                }
                var link = new DownloadLink(host, null, host.getHost(), url, true);
                value = call(host, method, new Class<?>[]{DownloadLink.class, Account.class}, link, account);
            }
            case "getFID", "requestFileInformation" -> {
                var host = (PluginForHost) plugin;
                var link = new DownloadLink(host, null, host.getHost(), url, true);
                value = call(host, method, new Class<?>[]{DownloadLink.class}, link);
                if (method.equals("requestFileInformation")) {
                    record.put("available", value == DownloadLink.AvailableStatus.TRUE);
                    record.put("follow", host.getBrowser().isFollowingRedirects());
                    record.put("exclusive", host.getBrowser().isCookiesExclusive());
                    return record;
                }
            }
            case "getFileTitle" -> {
                try {
                    value = call(plugin, method, new Class<?>[]{CryptedLink.class, Browser.class},
                            new CryptedLink(url), browser);
                } catch (InvocationTargetException failure) {
                    if (!(failure.getCause() instanceof NullPointerException missing)) throw failure;
                    var trace = missing.getStackTrace();
                    if (trace.length == 0 || !trace[0].getClassName().equals(owner)
                            || !trace[0].getMethodName().equals(method)) throw failure;
                    record.put("scalar", Map.of("kind", "null-receiver", "value", ""));
                    value = null;
                }
            }
            case "getURLTitle" -> value = call(plugin, method, new Class<?>[]{String.class}, fields[3]);
            case "generateContentURL" -> value = call(plugin, method,
                    new Class<?>[]{String.class, String.class, String.class}, fields[3], fields[4], fields[5]);
            case "decryptIt" -> {
                try {
                    var links = ((PluginForDecrypt) plugin).decryptIt(new CryptedLink(url), null);
                    record.put("links", links.stream().map(DownloadLink::getPluginPatternMatcher).toList());
                } catch (PluginException e) {
                    if (e.getLinkStatus() != LinkStatus.ERROR_PLUGIN_DEFECT) throw e;
                    record.put("scalar", Map.of("kind", "defect", "value", ""));
                }
                return record;
            }
            default -> throw new IllegalArgumentException("unreviewed method");
        }
        if (value != null && !(value instanceof String || value instanceof Boolean)) throw new IllegalStateException();
        record.putIfAbsent("scalar", Map.of("kind", value == null ? "null" : value instanceof Boolean ? "bool" : "text",
                "value", value == null ? "" : value.toString()));
        if (!registered.isEmpty()) {
            Pattern p = plugin instanceof PluginForHost host ? host.getSupportedLinks()
                    : ((PluginForDecrypt) plugin).getSupportedLinks();
            record.put("registered", new Object[]{p.pattern(), p.flags()});
        }
        return record;
    }

    public static void main(String[] args) {
        try {
            Application.setApplication(".jd_home");
            String line = new BufferedReader(new InputStreamReader(System.in, StandardCharsets.UTF_8)).readLine();
            if (line == null || line.length() > 32768) throw new IllegalArgumentException();
            String[] fields = line.split("\t", -1);
            if (fields.length != 7 && fields.length != 9) throw new IllegalArgumentException();
            for (int i = 3; i <= 5; i++) {
                fields[i] = fields[i].equals("-") ? null
                        : new String(Base64.getDecoder().decode(fields[i]), StandardCharsets.UTF_8);
            }
            var value = observe(fields, Integer.parseInt(args[0]));
            System.out.println("\nM0_RESULT " + Base64.getEncoder().encodeToString(JSonStorage.serializeToJsonByteArray(value)));
            System.exit(0);
        } catch (Throwable failure) {
            failure.printStackTrace();
            System.exit(1);
        }
    }
}
