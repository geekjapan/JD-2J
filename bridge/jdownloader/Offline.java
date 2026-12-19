import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.net.InetSocketAddress;
import java.util.List;
import java.util.Map;
import java.util.Objects;
import org.appwork.utils.Application;

// The adapter accepts only synthetic case URLs, never a caller-selected network destination.
public final class Offline {
    private static final String PREFIX = "https://legacy.invalid/";
    private static final String LINK = "https://example.invalid/a%2Fb";
    private static final String HOST = "https://yousenditdecrypted.com/download/m0";
    private final HttpServer origin;
    private String scenario;
    private int count;
    private boolean valid;

    private Offline() throws IOException {
        origin = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 1);
        origin.createContext("/", this::respond);
        origin.start();
    }

    private synchronized void respond(HttpExchange x) throws IOException {
        try (x) {
            boolean retry = scenario.equals("rate-limit") || scenario.equals("after-redirect");
            String path = retry ? (count == 0 ? "/start" : "/next") : "/m0a";
            String cookie = count == 0 ? null : "flow=fixture";
            if (!"GET".equals(x.getRequestMethod()) || !path.equals(x.getRequestURI().toString())
                    || !Objects.equals(cookie, x.getRequestHeaders().getFirst("Cookie"))
                    || count >= (retry ? 2 : 1)) {
                valid = false;
                x.sendResponseHeaders(400, -1);
                return;
            }
            count++;
            int status = 200;
            var headers = x.getResponseHeaders();
            if (retry && count == 1) {
                status = 302;
                headers.set("Location", "/next");
                headers.set("Set-Cookie", "flow=fixture; Path=/");
            } else if (retry) {
                if (scenario.equals("rate-limit")) status = 429;
            } else {
                headers.set("Set-Cookie", "fixture=ok; Path=/");
                if (scenario.equals("redirect")) {
                    headers.set("Location", LINK);
                    status = 302;
                } else if (scenario.equals("not-found")) status = 404;
            }
            x.sendResponseHeaders(status, -1);
        }
    }

    private static String quote(Object value) {
        if (!(value instanceof String text) || !text.matches("[a-zA-Z0-9.:/_%合成-]{1,512}"))
            throw new IllegalArgumentException();
        return "\"" + text + "\"";
    }

    private String invoke(String method, String url) throws Exception {
        if (!url.startsWith(PREFIX)) return null;
        String name = url.substring(PREFIX.length());
        String[] input;
        int expected;
        switch (name) {
            case "metadata", "existing", "missing" -> {
                if (!method.equals("fetch_metadata")) return null;
                boolean existing = name.equals("existing");
                input = new String[]{"host", existing ? HOST.replace("https:", "http:") : HOST,
                    name.equals("missing") ? "" : "file", "space", "v1", "合成.bin", "4096",
                    existing ? "original.bin" : "", existing ? "512" : ""};
                expected = 0;
            }
            case "redirect", "missing-location", "not-found" -> {
                if (!method.equals("crawl_links")) return null;
                input = new String[]{"crawl", "http://pin.it/m0a"};
                expected = 1;
            }
            case "rate-limit", "after-redirect" -> {
                if (!method.equals("check_availability")) return null;
                input = new String[]{"retry", "/start"};
                expected = 2;
            }
            default -> { return null; }
        }
        synchronized (this) {
            scenario = name;
            count = 0;
            valid = true;
        }
        var result = Bridge.run(input, origin.getAddress().getPort());
        synchronized (this) {
            if (!valid || count != expected) throw new IllegalStateException();
        }
        StringBuilder json = new StringBuilder("{\"api\":\"1.0\"");
        if (expected == 0) {
            if (!Boolean.TRUE.equals(result.get("exclusive"))) throw new IllegalStateException();
            json.append(",\"url\":").append(quote(result.get("normalized")));
            if (result.get("plan") instanceof Map<?, ?> plan) {
                if (!Boolean.FALSE.equals(plan.get("transfer_allowed"))) throw new IllegalStateException();
                json.append(",\"metadata\":{\"name\":").append(quote(plan.get("filename")))
                    .append(",\"size\":").append(((Number) plan.get("size")).longValue()).append("}");
            }
        } else if (!Boolean.TRUE.equals(result.get("cookie"))) {
            throw new IllegalStateException();
        } else if (result.get("links") instanceof List<?> links && !links.isEmpty()) {
            if (links.size() != 1) throw new IllegalStateException();
            json.append(",\"links\":[").append(quote(links.getFirst())).append("]");
        }
        if (result.get("retry_ms") instanceof Number ms)
            json.append(",\"retry_after_ms\":").append(ms.longValue());
        String status = result.get("error") == null ? "ok" : result.get("error").toString();
        return json.append(",\"status\":").append(quote(status)).append("}").toString();
    }

    public static void main(String[] args) {
        try {
            var adapter = new Offline();
            Wire.serve((method, url) -> {
                Application.setApplication(".jd_home");
                return adapter.invoke(method, url);
            });
        } catch (Throwable failure) {
            System.exit(1);
        }
    }
}
