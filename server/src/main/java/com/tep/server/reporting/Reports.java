package com.tep.server.reporting;

import java.math.BigDecimal;
import java.time.LocalDate;
import java.util.List;

/** Report DTOs. Money is BigDecimal (USD); dates are UTC calendar days (from and to are both inclusive). */
public final class Reports {

    private Reports() {
    }

    /** Counts of events carrying each flag (an event can carry several). */
    public record Quality(long unpriced, long usageUnavailable, long streamInterrupted, long approximateCost,
                          long sentExceedsOriginal, long timestampOutOfRange, long pricingTierUnmodeled) {
    }

    /**
     * spend: sum of cost_actual over events with a cost (includes approximate_cost events, excludes events with NULL cost).
     * tokensSaved/dollarsSaved: only events with technique_applied set and complete data (see docs/event-schema.md).
     * cacheHitRate: cached_tokens / tokens_sent over events that reported tokens; null when there are none.
     * lowerBound: true when stream_interrupted events contribute to spend or token totals. Those figures are LOWER BOUNDS
     * (only observed counts, unobserved counted as 0). lowerBoundSpend is the part of spend that comes from them.
     */
    public record Summary(LocalDate from, LocalDate to, long events, BigDecimal spend, long tokensSent, long tokensCached,
                          long tokensOutput, BigDecimal cacheHitRate, long tokensSaved, BigDecimal dollarsSaved,
                          long savingsEvents, Quality quality, boolean lowerBound, BigDecimal lowerBoundSpend,
                          long lowerBoundEvents) {
    }

    public record DayRow(LocalDate day, long events, BigDecimal spend, long tokensSent, long tokensOutput,
                         BigDecimal dollarsSaved, long lowerBoundEvents) {
    }

    /** One group (model, developer or source). other=true is the single aggregated "Other" row after the top 50. */
    public record GroupRow(String key, boolean other, long events, BigDecimal spend, long tokensSent, long tokensCached,
                           long tokensOutput, BigDecimal cacheHitRate, long lowerBoundEvents) {
    }

    public record SizeRow(String provider, String model, String source, long requests, long avgTokensSent,
                          long maxTokensSent, long avgOutputTokens) {
    }

    public record Dashboard(Summary summary, List<DayRow> byDay, List<GroupRow> byModel, List<GroupRow> byUser,
                            List<GroupRow> bySource, List<SizeRow> largestRequests) {
    }
}
