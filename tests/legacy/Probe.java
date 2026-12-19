import java.io.IOException;
import java.net.InetAddress;
import java.net.Socket;
import java.nio.file.Files;
import java.nio.file.Path;

public final class Probe {
    private static String result(String status) {
        return "{\"api\":\"1.0\",\"status\":\"" + status + "\"}";
    }

    public static void main(String[] args) throws Exception {
        if (args[0].equals("child")) {
            Thread.sleep(30_000);
            return;
        }
        if (args[0].equals("reaped")) {
            long child = Long.parseLong(args[1]);
            for (int i = 0; i < 100; i++) {
                if (ProcessHandle.of(child).isEmpty()) return;
                Thread.sleep(25);
            }
            throw new IOException("child survived");
        }
        Path home = Path.of(System.getProperty("user.home")).toRealPath();
        if (!home.equals(Path.of(".").toRealPath()) ||
            !home.equals(Path.of(System.getProperty("java.io.tmpdir")).toRealPath())) throw new IOException();
        Path marker = home.resolve("probe");
        Files.writeString(marker, Long.toString(ProcessHandle.current().pid()));
        Wire.serve((method, url) -> {
            if (!method.equals("fetch_metadata")) return null;
            return switch (url) {
                case "https://test.invalid/ready" -> result(Files.readString(marker));
                case "https://test.invalid/loopback" -> {
                    try (Socket s = new Socket(InetAddress.getByName("127.0.0.1"), Integer.parseInt(args[0]))) {
                        yield result(s.isConnected() ? "reachable" : "blocked");
                    } catch (IOException e) {
                        yield result("blocked");
                    }
                }
                case "https://test.invalid/child" -> {
                    var java = ProcessHandle.current().info().command().orElseThrow();
                    Process child = new ProcessBuilder(java, "-Xms8m", "-Xmx24m", "-cp",
                        System.getProperty("java.class.path"), "Probe", "child").start();
                    yield result(Long.toString(child.pid()));
                }
                case "https://test.invalid/crash" -> {
                    Runtime.getRuntime().halt(17);
                    yield null;
                }
                case "https://test.invalid/hang" -> {
                    Thread.sleep(30_000);
                    yield null;
                }
                case "https://test.invalid/error" -> throw new IllegalArgumentException("hidden");
                default -> null;
            };
        });
    }
}
