package com.tep.server.auth;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.security.SecureRandom;
import java.util.Base64;
import java.util.HexFormat;

public final class ApiKeys {

    public static final String INGEST = "ingest";
    public static final String READ = "read";
    private static final SecureRandom RANDOM = new SecureRandom();

    private ApiKeys() {
    }

    public static String generate() {
        return generate(INGEST);
    }

    /** Ingest keys start with "tep_", read keys with "tepr_", so they are not mixed up. */
    public static String generate(String scope) {
        byte[] b = new byte[32];
        RANDOM.nextBytes(b);
        return (READ.equals(scope) ? "tepr_" : "tep_") + Base64.getUrlEncoder().withoutPadding().encodeToString(b);
    }

    public static String hash(String rawKey) {
        try {
            return HexFormat.of().formatHex(
                    MessageDigest.getInstance("SHA-256").digest(rawKey.getBytes(StandardCharsets.UTF_8)));
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    /** Short non-secret identifier, safe to display. */
    public static String displayPrefix(String rawKey) {
        return rawKey.substring(0, Math.min(8, rawKey.length()));
    }
}
