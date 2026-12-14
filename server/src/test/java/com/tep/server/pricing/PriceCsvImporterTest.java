package com.tep.server.pricing;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.time.Instant;
import java.util.List;

import org.junit.jupiter.api.Test;

class PriceCsvImporterTest {

    private static final String H = PriceCsvImporter.HEADER;

    @Test
    void parsesRowsCommentsAndOptionalCachedPrice() {
        List<ModelPrice> p = PriceCsvImporter.parse(List.of(
                "# comment", H,
                "openai,m1,1.5,0.15,6,2025-01-01,",
                "anthropic,m2,3,,15,2025-02-01T12:00:00Z,3.75"));
        assertThat(p).hasSize(2);
        assertThat(p.get(0).effectiveFrom()).isEqualTo(Instant.parse("2025-01-01T00:00:00Z"));
        assertThat(p.get(1).cachedInputPerMtok()).isNull();
        assertThat(p.get(0).cacheWritePerMtok()).isNull();
        assertThat(p.get(1).cacheWritePerMtok()).isEqualByComparingTo("3.75");
        assertThat(p.get(1).effectiveFrom()).isEqualTo(Instant.parse("2025-02-01T12:00:00Z"));
    }

    @Test
    void parsesOptionalStandardMaxInputTokensColumnAndStillAcceptsTheOldHeader() {
        List<ModelPrice> p = PriceCsvImporter.parse(List.of(PriceCsvImporter.HEADER,
                "openai,big,1,,2,2025-01-01,,272000", "openai,small,1,,2,2025-01-01,,"));
        assertThat(p.get(0).standardMaxInputTokens()).isEqualTo(272000L);
        assertThat(p.get(1).standardMaxInputTokens()).isNull();
        List<ModelPrice> old = PriceCsvImporter.parse(List.of(PriceCsvImporter.HEADER_BASE, "openai,m,1,,2,2025-01-01,"));
        assertThat(old.get(0).standardMaxInputTokens()).isNull();
        assertThatThrownBy(() -> PriceCsvImporter.parse(List.of(PriceCsvImporter.HEADER, "p,m,1,,1,2025-01-01,,abc")))
                .hasMessageContaining("standard_max_input_tokens");
        assertThatThrownBy(() -> PriceCsvImporter.parse(List.of(PriceCsvImporter.HEADER, "p,m,1,,1,2025-01-01,,0")))
                .hasMessageContaining("must be > 0");
    }

    @Test
    void rejectsPlaceholderRowsAndReportsLineNumbers() {
        assertThatThrownBy(() -> PriceCsvImporter.parse(List.of(H, "REPLACE_ME_provider,REPLACE_ME_model,0,0,0,2025-01-01,")))
                .hasMessageContaining("line 2").hasMessageContaining("placeholder");
    }

    @Test
    void rejectsBadNumbersDatesAndWrongHeader() {
        assertThatThrownBy(() -> PriceCsvImporter.parse(List.of(H, "p,m,abc,,1,2025-01-01,"))).hasMessageContaining("input_per_mtok");
        assertThatThrownBy(() -> PriceCsvImporter.parse(List.of(H, "p,m,1,,1,01/02/2025,"))).hasMessageContaining("effective_from");
        assertThatThrownBy(() -> PriceCsvImporter.parse(List.of(H, "p,m,-1,,1,2025-01-01,"))).hasMessageContaining(">= 0");
        assertThatThrownBy(() -> PriceCsvImporter.parse(List.of("wrong,header"))).hasMessageContaining("expected header");
    }
}
