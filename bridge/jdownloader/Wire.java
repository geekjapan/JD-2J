import java.io.*;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.Arrays;
import java.util.regex.Pattern;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;

final class Wire {
    private static final int LIMIT = 65536;
    private static final Pattern REQUEST = Pattern.compile(
        "\\{\"api\":\"1\\.0\",\"method\":\"([a-z_]+)\",\"url\":\"([a-zA-Z0-9.:/_%-]+)\"\\}");

    interface Adapter {
        String invoke(String method, String url) throws Exception;
    }

    private static void field(OutputStream out, int number, byte[] value) throws IOException {
        out.write(8 * number + 2);
        int n = value.length;
        while (n >= 128) {
            out.write((n & 127) | 128);
            n >>>= 7;
        }
        out.write(n);
        out.write(value);
    }

    private static String read(ByteArrayInputStream in, int number) throws IOException {
        if (in.read() != 8 * number + 2) throw new IOException();
        int n = 0;
        for (int i = 0; i < 3; i++) {
            int b = in.read();
            if (b < 0 || (i > 0 && b == 0)) throw new IOException();
            n |= (b & 127) << (7 * i);
            if (b < 128) {
                if (n > in.available()) throw new IOException();
                return new String(in.readNBytes(n), StandardCharsets.UTF_8);
            }
        }
        throw new IOException();
    }

    private static ByteArrayInputStream authenticate(byte[] frame, Mac mac) throws IOException {
        int n = frame.length - 34;
        if (n < 2 || frame[n] != 42 || frame[n + 1] != 32) throw new IOException();
        mac.update(frame, 0, n);
        if (!MessageDigest.isEqual(mac.doFinal(), Arrays.copyOfRange(frame, n + 2, n + 34)))
            throw new IOException();
        var input = new ByteArrayInputStream(frame, 0, n);
        if (input.read() != 8 || input.read() != 1) throw new IOException();
        return input;
    }

    private static void send(DataOutputStream out, Mac mac, String id, String kind, String json) throws IOException {
        var bytes = new ByteArrayOutputStream();
        bytes.write(8);
        bytes.write(1);
        field(bytes, 2, id.getBytes(StandardCharsets.US_ASCII));
        field(bytes, 3, kind.getBytes(StandardCharsets.US_ASCII));
        field(bytes, 4, json.getBytes(StandardCharsets.UTF_8));
        field(bytes, 5, mac.doFinal(bytes.toByteArray()));
        if (bytes.size() > LIMIT) throw new IOException();
        out.writeInt(bytes.size());
        bytes.writeTo(out);
        out.flush();
    }

    static void serve(Adapter adapter) throws Exception {
        var in = new DataInputStream(new BufferedInputStream(System.in));
        var out = new DataOutputStream(System.out);
        System.setOut(new PrintStream(OutputStream.nullOutputStream()));
        System.setIn(InputStream.nullInputStream());
        byte[] key = new byte[32];
        in.readFully(key);
        var mac = Mac.getInstance("HmacSHA256");
        mac.init(new SecretKeySpec(key, "HmacSHA256"));
        Arrays.fill(key, (byte) 0);
        for (long i = 1; i > 0; i++) {
            int size = in.readInt();
            if (size <= 34 || size > LIMIT) throw new IOException();
            byte[] message = new byte[size];
            in.readFully(message);
            var input = authenticate(message, mac);
            String id = read(input, 2);
            if (!id.equals("r" + i) || !read(input, 3).equals("request")) throw new IOException();
            var m = REQUEST.matcher(read(input, 4));
            if (input.available() != 0 || !m.matches()) throw new IOException();
            try {
                String result = adapter.invoke(m.group(1), m.group(2));
                send(out, mac, id, result == null ? "error" : "result", result == null
                    ? "{\"api\":\"1.0\",\"code\":\"unsupported\"}" : result);
            } catch (IOException failure) {
                throw failure;
            } catch (Exception failure) {
                send(out, mac, id, "error", "{\"api\":\"1.0\",\"code\":\"unavailable\"}");
            }
        }
    }

    private Wire() {}
}
