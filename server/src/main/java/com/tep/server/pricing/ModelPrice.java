package com.tep.server.pricing;

import java.math.BigDecimal;
import java.time.Instant;

/**
 * Prices are USD per one million tokens.
 * cachedInputPerMtok (cache reads) and cacheWritePerMtok (cache creation) may be null: cached reads then bill at the
 * input price, and cache writes bill at the input price. Events with cache-creation tokens are always approximate
 * because the write retention tier (5m/1h, 30m/12h) is not modeled.
 * standardMaxInputTokens is the prompt-size threshold above which the provider prices differently (null = unknown).
 */
public record ModelPrice(
        String provider,
        String model,
        BigDecimal inputPerMtok,
        BigDecimal cachedInputPerMtok,
        BigDecimal outputPerMtok,
        BigDecimal cacheWritePerMtok,
        Instant effectiveFrom,
        Long standardMaxInputTokens) {

    public ModelPrice(String provider, String model, BigDecimal inputPerMtok, BigDecimal cachedInputPerMtok,
                      BigDecimal outputPerMtok, BigDecimal cacheWritePerMtok, Instant effectiveFrom) {
        this(provider, model, inputPerMtok, cachedInputPerMtok, outputPerMtok, cacheWritePerMtok, effectiveFrom, null);
    }
}
