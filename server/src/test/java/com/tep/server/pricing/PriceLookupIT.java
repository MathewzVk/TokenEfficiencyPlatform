package com.tep.server.pricing;

import static org.assertj.core.api.Assertions.assertThat;

import java.math.BigDecimal;
import java.time.Instant;

import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;

import com.tep.server.IntegrationTestBase;

class PriceLookupIT extends IntegrationTestBase {

    @Autowired
    PriceRepository prices;

    private static ModelPrice p(String in, String from) {
        return new ModelPrice("openai", "m", new BigDecimal(in), null, new BigDecimal("10"), null, Instant.parse(from));
    }

    @Test
    void picksPriceEffectiveAtEventTime() {
        prices.upsert(p("1", "2025-01-01T00:00:00Z"));
        prices.upsert(p("2", "2025-06-01T00:00:00Z"));

        assertThat(prices.findEffective("openai", "m", Instant.parse("2024-12-31T23:59:59Z"))).isEmpty();
        assertThat(prices.findEffective("openai", "m", Instant.parse("2025-01-01T00:00:00Z")).orElseThrow().inputPerMtok())
                .isEqualByComparingTo("1");
        assertThat(prices.findEffective("openai", "m", Instant.parse("2025-05-31T23:59:59Z")).orElseThrow().inputPerMtok())
                .isEqualByComparingTo("1");
        assertThat(prices.findEffective("openai", "m", Instant.parse("2025-06-01T00:00:00Z")).orElseThrow().inputPerMtok())
                .isEqualByComparingTo("2");
        assertThat(prices.findEffective("openai", "m", Instant.parse("2030-01-01T00:00:00Z")).orElseThrow().inputPerMtok())
                .isEqualByComparingTo("2");
    }

    @Test
    void isScopedByProviderAndModel() {
        prices.upsert(p("1", "2025-01-01T00:00:00Z"));
        assertThat(prices.findEffective("anthropic", "m", Instant.now())).isEmpty();
        assertThat(prices.findEffective("openai", "other", Instant.now())).isEmpty();
    }

    @Test
    void upsertReplacesSameEffectiveDate() {
        prices.upsert(p("1", "2025-01-01T00:00:00Z"));
        prices.upsert(p("5", "2025-01-01T00:00:00Z"));
        assertThat(prices.findEffective("openai", "m", Instant.now()).orElseThrow().inputPerMtok()).isEqualByComparingTo("5");
    }
}
