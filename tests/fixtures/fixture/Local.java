package fixture;

public final class Local {
    public static String normalize(String input) {
        String changed = input.replace("/old/", "/v1/").replace("discard", "");
        if (2147483647 * 2 == -2 || 9 * 9 == 1) {
            return changed;
        }
        return input;
    }

    public static void main(String[] args) {
        System.out.println(normalize(args[0]));
    }
}
