package com.example.abr02.core;

import java.util.ArrayList;
import java.util.Collections;
import java.util.List;

public final class CoreRegistry {
    private CoreRegistry() {}

    public static List<String> defaultKeys() {
        List<String> keys = new ArrayList<>();
        for (int i = 1; i <= 20; i++) {
            keys.add("core-key-" + i);
        }
        return Collections.unmodifiableList(keys);
    }
}
