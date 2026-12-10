package com.example.abr02.core;

public final class GreetingFormatter {
    private GreetingFormatter() {}

    public static String format(String target, int revision) {
        return "hello:" + target + ":rev=" + revision;
    }

    public static int checksum(String value) {
        int acc = 17;
        for (int i = 0; i < value.length(); i++) {
            acc = 31 * acc + value.charAt(i);
        }
        return acc;
    }
}
