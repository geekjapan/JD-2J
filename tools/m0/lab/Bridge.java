import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.lang.reflect.InvocationTargetException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import jd.http.Browser;
import java.util.Base64;
import java.util.HashMap;
import java.util.Map;
import java.util.List;
import jd.plugins.CryptedLink;
import jd.plugins.DownloadLink;
import jd.plugins.LinkStatus;
import jd.plugins.PluginException;
import org.appwork.storage.JSonStorage;
import org.appwork.utils.Application;
import org.jdownloader.plugins.controller.PluginClassLoader;
import org.jdownloader.plugins.controller.crawler.CrawlerPluginController;
import org.jdownloader.plugins.controller.host.HostPluginController;

public final class Bridge {
    private static final String RETRY = "jd.plugins.hoster.AmazonCloud";
    private static final String HOST = "jd.plugins.hoster.HightailCom";
    private static final String CRAWLER = "jd.plugins.decrypter.PinterestComShorturl";

    static Map<String, Object> run(String[] input, int port) throws Exception {
        var result = new HashMap<String, Object>();
        var loader = PluginClassLoader.getInstance().getChild();
        loader.setCreateDummyLibs(false);
        String url = input[1];
        result.put("error", null);
        result.put("retry_ms", null);
        if (input[0].equals("host")) {
            var lazy = HostPluginController.getInstance().list().stream()
                    .filter(p -> HOST.equals(p.getClassName())).findFirst().orElseThrow();
            var plugin = lazy.newInstance(loader, false);
            if (!plugin.getClass().getName().equals(HOST)) throw new IllegalStateException("unexpected host");
            plugin.setBrowser(plugin.createNewBrowserInstance());
            if (!lazy.canHandle(url)) throw new IllegalArgumentException("fixture does not match plugin");
            var link = new DownloadLink(plugin, null, plugin.getHost(), url, true);
            String[] keys = {"fileid", "spaceid", "versionid", "directname"};
            for (int i = 0; i < keys.length; i++)
                if (!input[i + 2].isEmpty()) link.setProperty(keys[i], input[i + 2]);
            link.setProperty("directsize", Long.parseLong(input[6]));
            if (!input[7].isEmpty()) link.setFinalFileName(input[7]);
            if (!input[8].isEmpty()) link.setVerifiedFileSize(Long.parseLong(input[8]));
            plugin.correctDownloadLink(link);
            try {
                result.put("available", plugin.requestFileInformation(link).name());
            } catch (PluginException e) {
                failure(result, e);
            }
            var field = plugin.getClass().getDeclaredField("dllink");
            field.setAccessible(true);
            result.put("normalized", link.getPluginPatternMatcher());
            if (Boolean.getBoolean("jd2j.observations")) {
                var metadata = new HashMap<String, Object>();
                metadata.put("name", link.getFinalFileName());
                long size = link.getVerifiedFileSize();
                metadata.put("size", size == -1 ? null : size);
                result.put("metadata", metadata);
            }
            result.put("plan", field.get(plugin) == null ? null : Map.of(
                    "url", field.get(plugin), "filename", link.getFinalFileName(),
                    "size", link.getVerifiedFileSize(), "transfer_allowed", false));
            result.put("exclusive", plugin.getBrowser().isCookiesExclusive());
            result.put("follow", plugin.getBrowser().isFollowingRedirects());
        } else if (input[0].equals("crawl")) {
            var lazy = CrawlerPluginController.getInstance().list().stream()
                    .filter(p -> CRAWLER.equals(p.getClassName())).findFirst().orElseThrow();
            var plugin = lazy.newInstance(loader, false);
            if (!plugin.getClass().getName().equals(CRAWLER)) throw new IllegalStateException("unexpected crawler");
            var browser = plugin.createNewBrowserInstance();
            if (!lazy.canHandle(url)) throw new IllegalArgumentException("fixture does not match plugin");
            url = "http://127.0.0.1:" + port + "/m0a";
            plugin.setBrowser(browser);
            result.put("links", List.of());
            try {
                var links = plugin.decryptIt(new CryptedLink(url), null);
                result.put("links", links.stream().map(DownloadLink::getPluginPatternMatcher).toList());
            } catch (PluginException e) {
                failure(result, e);
            }
            result.put("follow", browser.isFollowingRedirects());
            result.put("cookie", "ok".equals(browser.getCookie(url, "fixture")));
        } else if (input[0].equals("retry")) {
            var lazy = HostPluginController.getInstance().list().stream()
                    .filter(p -> RETRY.equals(p.getClassName())).findFirst().orElseThrow();
            var plugin = lazy.newInstance(loader, false);
            if (!plugin.getClass().getName().equals(RETRY)) throw new IllegalStateException("unexpected handler");
            var method = plugin.getClass().getDeclaredMethod("getPage", Browser.class, String.class);
            method.setAccessible(true);
            var browser = plugin.createNewBrowserInstance();
            browser.setFollowRedirects(true);
            browser.addAllowedResponseCodes(429);
            String address = "http://127.0.0.1:" + port + "/start";
            try {
                method.invoke(null, browser, address);
            } catch (InvocationTargetException cause) {
                if (cause.getCause() instanceof PluginException e) failure(result, e);
                else throw cause;
            }
            result.put("cookie", browser.getCookie(address, "flow") != null);
        } else {
            throw new IllegalArgumentException("unknown job");
        }
        return result;
    }

    private static void failure(Map<String, Object> result, PluginException e) throws PluginException {
        if (e.getLinkStatus() == LinkStatus.ERROR_FILE_NOT_FOUND) result.put("error", "not-found");
        else if (e.getLinkStatus() == LinkStatus.ERROR_TEMPORARILY_UNAVAILABLE) result.put("error", "temporary");
        else throw e;
        if (e.getValue() >= 0) result.put("retry_ms", e.getValue());
    }

    public static void main(String[] args) {
        try {
            String record = new BufferedReader(new InputStreamReader(System.in, StandardCharsets.UTF_8)).readLine();
            if ("hang".equals(record) || "crash".equals(record)) {
                Process child = new ProcessBuilder("/bin/sleep", "60").start();
                Files.writeString(Path.of("/work", record + ".pid"), Long.toString(child.pid()));
                if ("hang".equals(record)) Thread.sleep(60_000);
                else Runtime.getRuntime().halt(23);
            }
            if (record == null || record.length() > 1024) throw new IllegalArgumentException("bad frame");
            Application.setApplication(".jd_home");
            var result = run(record.split("\t", -1), Integer.parseInt(args[0]));
            System.out.println("\nM0_RESULT " + Base64.getEncoder().encodeToString(JSonStorage.serializeToJsonByteArray(result)));
            System.exit(0);
        } catch (Throwable failure) {
            failure.printStackTrace();
            System.exit(1);
        }
    }
}
