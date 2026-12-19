import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.function.BooleanSupplier;
import jd.SecondLevelLaunch;
import jd.controlling.AccountController;
import jd.controlling.downloadcontroller.DownloadController;
import jd.controlling.downloadcontroller.DownloadWatchDog;
import jd.controlling.linkcollector.LinkCollector;
import jd.controlling.reconnect.ReconnectConfig;
import jd.plugins.DownloadLink;
import jd.plugins.FilePackage;
import org.appwork.shutdown.ShutdownController;
import org.appwork.storage.config.JsonConfig;
import org.appwork.utils.Application;
import org.jdownloader.api.RemoteAPIConfig;
import org.jdownloader.api.myjdownloader.MyJDownloaderController;
import org.jdownloader.api.myjdownloader.MyJDownloaderSettings;
import org.jdownloader.plugins.FinalLinkState;
import org.jdownloader.plugins.controller.host.HostPluginController;
import org.jdownloader.plugins.controller.host.PluginFinder;
import org.jdownloader.settings.AutoDownloadStartOption;
import org.jdownloader.settings.GeneralSettings;
import org.jdownloader.startup.Main;
import org.jdownloader.updatev2.UpdateController;

public final class Baseline {
    private static final Path work = Path.of("/work/trial");

    private static void await(String event, BooleanSupplier check) throws InterruptedException {
        long started = System.nanoTime();
        while (!check.getAsBoolean()) {
            if (System.nanoTime() - started > 40_000_000_000L) throw new IllegalStateException(event);
            Thread.sleep(5);
        }
    }

    private static void configure() {
        Application.setApplication(".jd_home");
        var api = JsonConfig.create(RemoteAPIConfig.class);
        api.setHeadlessMyJDownloaderMandatory(false);
        api.setDeprecatedApiLocalhostOnly(true);
        api.setDeprecatedApiEnabled(true);
        api.setExternInterfaceEnabled(false);
        JsonConfig.create(MyJDownloaderSettings.class).setAutoConnectEnabledV2(false);
        JsonConfig.create(ReconnectConfig.class).setAutoReconnectEnabled(false);
        var prefs = JsonConfig.create(GeneralSettings.class);
        prefs.setAutoStartDownloadOption(AutoDownloadStartOption.NEVER);
        prefs.setUseAvailableAccounts(false);
        prefs.setMaxChunksPerFile(1);
        prefs.setMaxDownloadsPerHostEnabled(false);
        prefs.setDownloadSpeedLimitEnabled(false);
        prefs.setAutoMaxDownloadsSpeedLimit(0);
    }

    private static boolean ready() {
        return SecondLevelLaunch.INIT_COMPLETE.isReached()
                && SecondLevelLaunch.HOST_PLUGINS_COMPLETE.isReached()
                && DownloadController.DOWNLOADLIST_LOADED.isReached()
                && LinkCollector.CRAWLERLIST_LOADED.isReached()
                && SecondLevelLaunch.ACCOUNTLIST_LOADED.isReached()
                && SecondLevelLaunch.EXTENSIONS_LOADED.isReached()
                && DownloadWatchDog.getInstance().isIdle();
    }

    private static long transfer(int port, int count) throws Exception {
        JsonConfig.create(GeneralSettings.class).setMaxSimultaneDownloads(count);
        var controller = DownloadController.getInstance();
        var watch = DownloadWatchDog.getInstance();
        var batch = FilePackage.getInstance();
        batch.setDownloadDirectory(work.toString());
        var links = new ArrayList<DownloadLink>();
        for (int i = 0; i < count; i++) {
            String name = "sample-" + count + "-" + i + ".bin";
            String url = "directhttp://http://127.0.0.1:" + port + "/" + name;
            var link = new DownloadLink(null, name, "DirectHTTP", url, true);
            var plugin = new PluginFinder().assignPlugin(link, true);
            if (plugin == null || !plugin.getClass().getName().equals("jd.plugins.hoster.DirectHTTP"))
                throw new IllegalStateException("DirectHTTP required");
            plugin.correctDownloadLink(link);
            link.setForcedFileName(name);
            link.setProperty("requestType", "HEAD");
            link.setProperty("forcenochunk", true);
            link.setProperty("forcenochunkload", true);
            batch.add(link);
            links.add(link);
        }
        controller.addAll(List.of(batch));
        await("enqueue", () -> batch.getControlledBy() == controller && controller.getPackagesCopy().contains(batch));
        long start = System.nanoTime();
        watch.startDownloads();
        await("finish " + count, () -> links.stream().allMatch(link -> link.getFinalLinkState() != null
                && link.getDownloadLinkController() == null) && watch.isIdle());
        long duration = System.nanoTime() - start;
        for (var link : links) {
            if (link.getFinalLinkState() != FinalLinkState.FINISHED || !Files.isRegularFile(work.resolve(link.getName())))
                throw new IOException("failed transfer " + link.getFinalLinkState());
        }
        return duration;
    }

    public static void main(String[] args) {
        int exit = 1;
        try {
            configure();
            boolean warm = Application.getTempResource("hosterCache").length() > 0;
            Main.main(new String[]{"-n", "-console"});
            await("startup", Baseline::ready);
            if (!AccountController.getInstance().list().isEmpty()
                    || MyJDownloaderController.getInstance().getConnectThread() != null
                    || UpdateController.getInstance().getHandler() != null)
                throw new IllegalStateException("expected offline profile");
            int count = HostPluginController.getInstance().list().size();
            Files.writeString(work.resolve("ready"), count + " " + warm);
            await("sample", () -> Files.exists(work.resolve("sampled")));
            if (!ready()) throw new IllegalStateException("unexpected activity");
            if (!args[0].equals("seed")) {
                int port = Integer.parseInt(args[0]);
                for (int job : List.of(1, 2))
                    Files.writeString(work.resolve("elapsed-" + job), Long.toString(transfer(port, job)));
            }
            Files.writeString(work.resolve("complete"), "ok");
            exit = 0;
        } catch (Throwable failure) {
            failure.printStackTrace();
        } finally {
            ShutdownController.getInstance().setExitCode(exit);
            ShutdownController.getInstance().requestShutdown(true);
        }
    }
}
