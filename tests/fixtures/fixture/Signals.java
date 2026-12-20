package fixture;

public final class Signals {
    public static String getURLTitle(String value) {
        if (value == null) return null;
        if (value.matches("doc-[0-9]{2}")) return "ok:" + value;
        return "";
    }

    public static String generateContentURL(String origin, String key, String area) {
        return origin + "/resources/" + area + "?key=" + key;
    }

    public static void main(String[] args) {
        String out = args[0].equals("title")
                ? getURLTitle(args.length == 1 ? null : args[1])
                : generateContentURL(args[1], args.length == 4 ? args[3] : null, args[2]);
        System.out.print(out == null ? "null" : "text=" + out);
    }
}
