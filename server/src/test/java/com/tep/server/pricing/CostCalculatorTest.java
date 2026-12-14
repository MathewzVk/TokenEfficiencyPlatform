package com.tep.server.pricing;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.math.BigDecimal;
import java.time.Instant;

import org.junit.jupiter.api.Test;

import com.tep.server.pricing.CostCalculator.Costs;

class CostCalculatorTest {

    // input $3/M, cached read $0.30/M, output $15/M, cache write $3.75/M (test numbers only, not real prices)
    private static final ModelPrice FULL = price("3", "0.30", "15", "3.75");
    private static final ModelPrice NO_CACHE_PRICES = price("3", null, "15", null);

    private static ModelPrice price(String in, String cached, String out, String write) {
        return new ModelPrice("p", "m", new BigDecimal(in), cached == null ? null : new BigDecimal(cached),
                new BigDecimal(out), write == null ? null : new BigDecimal(write), Instant.EPOCH);
    }

    private static void assertCost(BigDecimal actual, String expected) {
        assertThat(actual).isEqualByComparingTo(expected);
    }

    @Test
    void plainInputAndOutput() {
        Costs c = CostCalculator.compute(FULL, 1_000_000, 1_000_000, 0, 0, 100_000);
        assertCost(c.actual(), "4.5");
        assertCost(c.withoutSavings(), "4.5");
        assertThat(c.approximate()).isFalse();
    }

    @Test
    void cachedReadsBillAtCachedRate() {
        Costs c = CostCalculator.compute(FULL, 1_000_000, 1_000_000, 800_000, 0, 0);
        assertCost(c.actual(), "0.84"); // 200k*3 + 800k*0.3 per M
    }

    @Test
    void cachedReadsFallBackToInputPriceWhenNoCachedPrice() {
        Costs c = CostCalculator.compute(NO_CACHE_PRICES, 1_000_000, 1_000_000, 800_000, 0, 0);
        assertCost(c.actual(), "3");
        assertThat(c.approximate()).isFalse();
    }

    @Test
    void cacheWritesBillAtWriteRate() {
        Costs c = CostCalculator.compute(FULL, 1_000_000, 1_000_000, 300_000, 200_000, 0);
        assertCost(c.actual(), "2.34"); // 500k*3 + 300k*0.3 + 200k*3.75 = 1.5 + 0.09 + 0.75
        assertThat(c.approximate()).as("cache writes are always approximate: the retention tier is not modeled").isTrue();
    }

    @Test
    void nullCacheWritePriceUsesInputRateAndIsApproximate() {
        Costs c = CostCalculator.compute(NO_CACHE_PRICES, 1_000_000, 1_000_000, 0, 200_000, 0);
        assertCost(c.actual(), "3");
        assertThat(c.approximate()).isTrue();
    }

    @Test
    void nullCacheWritePriceIsNotApproximateWhenNoWrites() {
        assertThat(CostCalculator.compute(NO_CACHE_PRICES, 10, 10, 0, 0, 0).approximate()).isFalse();
    }

    @Test
    void reasoningTokensAreBilledAsOutputNotAddedTwice() {
        Costs c = CostCalculator.compute(FULL, 0, 0, 0, 0, 100_000);
        assertCost(c.actual(), "1.5");
    }

    @Test
    void removedTokensArePricedAtNormalInputRateAndCacheUnchanged() {
        // 400k removed from the uncached part; 200k cached reads stay as they were
        Costs c = CostCalculator.compute(FULL, 1_000_000, 600_000, 200_000, 0, 0);
        assertCost(c.actual(), "1.26");          // 400k*3 + 200k*0.3 = 1.2 + 0.06
        assertCost(c.withoutSavings(), "2.46");  // + 400k*3 = 1.2
    }

    @Test
    void sentExceedingOriginalGivesNegativeSavings() {
        Costs c = CostCalculator.compute(FULL, 500_000, 600_000, 0, 0, 0);
        assertCost(c.actual(), "1.8");
        assertCost(c.withoutSavings(), "1.5");
    }

    @Test
    void zeroTokensCostNothing() {
        Costs c = CostCalculator.compute(FULL, 0, 0, 0, 0, 0);
        assertCost(c.actual(), "0");
        assertCost(c.withoutSavings(), "0");
    }

    @Test
    void smallCountsKeepPrecision() {
        assertCost(CostCalculator.compute(FULL, 1, 1, 0, 0, 1).actual(), "0.000018");
    }

    @Test
    void impossibleCacheCountsAreRejected() {
        assertThatThrownBy(() -> CostCalculator.compute(FULL, 10, 10, 11, 0, 0)).isInstanceOf(IllegalArgumentException.class);
        assertThatThrownBy(() -> CostCalculator.compute(FULL, 10, 10, 6, 5, 0)).isInstanceOf(IllegalArgumentException.class);
    }
}
