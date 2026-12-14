package com.tep.server.pricing;

import java.math.BigDecimal;
import java.math.RoundingMode;

/**
 * Cost model (USD), with N = tokens_sent, c = cached (cache read) tokens, w = cache creation tokens,
 * both subsets of N and disjoint from each other:
 * <pre>
 *   cost_actual          = (N - c - w) * input + c * cached_input + w * cache_write + output_tokens * output
 *   removed              = tokens_original - tokens_sent            (may be negative)
 *   cost_without_savings = cost_actual + removed * input             (removed tokens at the normal uncached input rate)
 * </pre>
 * cached_tokens and cache_creation_tokens are unchanged between original and sent because the stable prefix is
 * never modified. Reasoning tokens are a subset of output tokens and are not billed separately.
 * Null cached price: reads bill at the input price. Null cache-write price: writes bill at the input price.
 * Any event with cache-creation tokens is marked approximate (the write retention tier is not modeled).
 */
public final class CostCalculator {

    public static final int SCALE = 10;
    private static final BigDecimal MILLION = BigDecimal.valueOf(1_000_000);

    public record Costs(BigDecimal actual, BigDecimal withoutSavings, boolean approximate) {
    }

    private CostCalculator() {
    }

    public static Costs compute(ModelPrice p, long tokensOriginal, long tokensSent, long cachedTokens,
                                long cacheCreationTokens, long outputTokens) {
        if (cachedTokens < 0 || cacheCreationTokens < 0 || cachedTokens + cacheCreationTokens > tokensSent) {
            throw new IllegalArgumentException("cached + cache creation tokens exceed tokens_sent");
        }
        BigDecimal cachedPrice = p.cachedInputPerMtok() != null ? p.cachedInputPerMtok() : p.inputPerMtok();
        // Cache writes are always approximate: the retention tier (5m/1h, 30m/12h) is not modeled, so the rate may be wrong.
        boolean approximate = cacheCreationTokens > 0;
        BigDecimal writePrice = p.cacheWritePerMtok() != null ? p.cacheWritePerMtok() : p.inputPerMtok();

        BigDecimal actualRaw = BigDecimal.valueOf(tokensSent - cachedTokens - cacheCreationTokens).multiply(p.inputPerMtok())
                .add(BigDecimal.valueOf(cachedTokens).multiply(cachedPrice))
                .add(BigDecimal.valueOf(cacheCreationTokens).multiply(writePrice))
                .add(BigDecimal.valueOf(outputTokens).multiply(p.outputPerMtok()));
        BigDecimal withoutRaw = actualRaw.add(BigDecimal.valueOf(tokensOriginal - tokensSent).multiply(p.inputPerMtok()));
        return new Costs(scale(actualRaw), scale(withoutRaw), approximate);
    }

    private static BigDecimal scale(BigDecimal perMillion) {
        return perMillion.divide(MILLION, SCALE, RoundingMode.HALF_UP);
    }
}
