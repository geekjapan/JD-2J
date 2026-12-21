package fixture;

import java.net.URI;
import java.util.ArrayList;
import java.util.List;

/** Independent reference for the two small, offline class contracts in test_classes.py. */
public final class ClassOracle {
    private record Page(int status, String body) {
        String field(String name, String pattern) {
            for (String part : body.split(";")) {
                if (part.startsWith(name + "=")) {
                    String text = part.substring(name.length() + 1);
                    if (text.matches(pattern)) return text;
                }
            }
            throw new IllegalArgumentException();
        }

        String file() {
            return field("name", "[a-z]+[.]bin");
        }

        String link(URI url, String key) {
            return url.resolve(field(key, "[.][.]/data/[a-z]+")).toASCIIString();
        }
    }

    private static final class Hoster {
        String metadata(Page p) {
            return "\"metadata\":{\"name\":\"" + p.file() + "\",\"size\":4096}";
        }

        String prepare(URI url, Page p) {
            return "\"plan\":{\"api\":\"1.0\",\"url\":\"" + p.link(url, "path") + "\",\"method\":\"GET\","
                    + "\"name\":\"" + p.file() + "\",\"expires_ms\":1735689660000,\"split\":false,"
                    + "\"resume\":false,\"connections\":1,\"bytes_per_second\":0,\"retryable\":true,\"retries\":1}";
        }
    }

    private static final class Crawler {
        String crawl(URI url, Page p) {
            return "\"links\":[\"" + p.link(url, "path") + "\",\"" + p.link(url, "alt") + "\"]";
        }
    }

    public static void main(String[] args) {
        var host = new Hoster();
        var url = URI.create(args[1]);
        if (!url.toString().matches("https://files[.]example/item/[a-z]+")) throw new IllegalArgumentException();
        var methods = switch (args[0]) {
            case "hoster" -> List.of("fetch_metadata", "prepare_download");
            case "crawler" -> List.of("crawl_links");
            default -> throw new IllegalArgumentException();
        };
        List<String> calls = new ArrayList<>();
        int i = 2;
        for (String method : methods) {
            var page = new Page(Integer.parseInt(args[i++]), args[i++]);
            String result = "null";
            String error = "";
            if (page.status() != 200) {
                error = "unavailable";
            } else {
                try {
                    String value = switch (method) {
                        case "fetch_metadata" -> host.metadata(page);
                        case "prepare_download" -> host.prepare(url, page);
                        case "crawl_links" -> new Crawler().crawl(url, page);
                        default -> throw new IllegalArgumentException();
                    };
                    result = "{\"api\":\"1.0\"," + value + "}";
                } catch (IllegalArgumentException malformed) {
                    error = "invalid";
                }
            }
            calls.add("{\"Method\":\"" + method + "\",\"Calls\":[{\"method\":\"GET\",\"url\":\"" + url
                    + "\",\"follow\":false,\"session\":false}],\"Result\":" + result + ",\"Error\":\"" + error + "\"}");
            if (!error.isEmpty()) break;
        }
        System.out.println(calls);
    }
}
