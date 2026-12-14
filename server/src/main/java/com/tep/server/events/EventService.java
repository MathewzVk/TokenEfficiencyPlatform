package com.tep.server.events;

import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Iterator;
import java.util.List;
import java.util.Objects;
import java.util.Optional;
import java.util.Set;
import java.util.stream.Collectors;

import com.fasterxml.jackson.databind.DeserializationFeature;
import com.fasterxml.jackson.databind.JsonMappingException;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.tep.server.events.IngestResponse.EventResult;
import com.tep.server.pricing.CostCalculator;
import com.tep.server.pricing.CostCalculator.Costs;
import com.tep.server.pricing.ModelPrice;
import com.tep.server.pricing.PriceRepository;

import jakarta.validation.ConstraintViolation;
import jakarta.validation.Validator;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.stereotype.Service;

@Service
public class EventService {

    static final Duration MAX_PAST_SKEW = Duration.ofHours(24);
    static final Duration MAX_FUTURE_SKEW = Duration.ofMinutes(5);
    static final int MAX_TAG_KEYS = 20;
    private static final Set<String> REJECTED_FIELDS = Set.of("cost_actual", "cost_without_savings");
    private static final Set<String> KNOWN_FIELDS = Arrays.stream(EventRequest.class.getRecordComponents())
            .map(c -> snake(c.getName()))
            .collect(Collectors.toUnmodifiableSet());

    private final ObjectMapper mapper;
    private final Validator validator;
    private final PriceRepository prices;
    private final EventRepository events;
    private final Clock clock;
    private final int maxBatch;
    private final int maxTagsBytes;
    /** Service tiers priced at the standard rate, per provider (from the providers' API docs; configurable). */
    private final java.util.Map<String, List<String>> standardTiers;

    public EventService(ObjectMapper mapper, Validator validator, PriceRepository prices, EventRepository events,
                        Clock clock,
                        @Value("${tep.events.max-batch-size}") int maxBatch,
                        @Value("${tep.events.max-tags-bytes}") int maxTagsBytes,
                        @Value("${tep.pricing.standard-tiers.openai:default}") List<String> openaiStandardTiers,
                        @Value("${tep.pricing.standard-tiers.anthropic:standard}") List<String> anthropicStandardTiers) {
        this.mapper = mapper.copy().disable(DeserializationFeature.FAIL_ON_UNKNOWN_PROPERTIES);
        this.validator = validator;
        this.prices = prices;
        this.events = events;
        this.clock = clock;
        this.maxBatch = maxBatch;
        this.maxTagsBytes = maxTagsBytes;
        this.standardTiers = java.util.Map.of("openai", openaiStandardTiers, "anthropic", anthropicStandardTiers);
    }

    public int maxBatch() {
        return maxBatch;
    }

    public IngestResponse ingest(long projectId, List<JsonNode> rawEvents) {
        List<EventResult> results = new ArrayList<>(rawEvents.size());
        int accepted = 0, duplicates = 0, failed = 0, ignored = 0;
        for (int i = 0; i < rawEvents.size(); i++) {
            JsonNode raw = rawEvents.get(i);
            ignored += countUnknown(raw);
            EventResult r = ingestOne(projectId, i, raw);
            results.add(r);
            switch (r.status()) {
                case "accepted" -> accepted++;
                case "error" -> failed++;
                default -> duplicates++;
            }
        }
        return new IngestResponse(accepted, duplicates, failed, ignored, results);
    }

    private static String snake(String camel) {
        return camel.replaceAll("([a-z0-9])([A-Z])", "$1_$2").toLowerCase();
    }

    private static int countUnknown(JsonNode raw) {
        int n = 0;
        if (raw != null && raw.isObject()) {
            for (Iterator<String> it = raw.fieldNames(); it.hasNext(); ) {
                String f = it.next();
                if (!KNOWN_FIELDS.contains(f) && !REJECTED_FIELDS.contains(f)) n++;
            }
        }
        return n;
    }

    private EventResult ingestOne(long projectId, int index, JsonNode raw) {
        if (raw == null || !raw.isObject()) {
            return EventResult.error(index, "event must be a JSON object");
        }
        for (String f : REJECTED_FIELDS) {
            if (raw.has(f)) {
                return EventResult.error(index, f + " is computed by the server and must not be sent");
            }
        }
        EventRequest e;
        try {
            e = mapper.treeToValue(raw, EventRequest.class);
        } catch (JsonMappingException ex) {
            // Never echo values back: report only the offending field path.
            String path = ex.getPath().stream().map(JsonMappingException.Reference::getFieldName)
                    .filter(Objects::nonNull).map(EventService::snake).collect(Collectors.joining("."));
            return EventResult.error(index, "invalid field" + (path.isEmpty() ? "" : ": " + path));
        } catch (Exception ex) {
            return EventResult.error(index, "malformed event");
        }

        String violations = validator.validate(e).stream()
                .map((ConstraintViolation<EventRequest> v) -> snake(v.getPropertyPath().toString()) + " " + v.getMessage())
                .sorted().collect(Collectors.joining("; "));
        if (!violations.isEmpty()) {
            return EventResult.error(index, violations);
        }
        boolean usageUnavailable = Boolean.TRUE.equals(e.usageUnavailable());
        boolean interrupted = Boolean.TRUE.equals(e.streamInterrupted());
        String semantic = checkSemantics(projectId, e, usageUnavailable, interrupted);
        if (semantic != null) {
            return EventResult.error(index, semantic);
        }
        String tagsJson;
        try {
            tagsJson = mapper.writeValueAsString(e.tags() == null || e.tags().isNull() ? mapper.createObjectNode() : e.tags());
        } catch (Exception ex) {
            return EventResult.error(index, "tags: not serializable");
        }
        if (tagsJson.getBytes(StandardCharsets.UTF_8).length > maxTagsBytes) {
            return EventResult.error(index, "tags: exceeds " + maxTagsBytes + " bytes");
        }

        List<String> flags = new ArrayList<>();
        Instant now = clock.instant();
        Instant createdAt = e.createdAt();
        if (createdAt == null || createdAt.isBefore(now.minus(MAX_PAST_SKEW)) || createdAt.isAfter(now.plus(MAX_FUTURE_SKEW))) {
            if (createdAt != null) flags.add("timestamp_out_of_range");
            createdAt = now;
        }

        BigDecimalPair costs = null;
        boolean unpriced = false;
        if (usageUnavailable) {
            flags.add("usage_unavailable");
        } else {
            if (interrupted) flags.add("stream_interrupted");
            if (e.tokensSent() != null) {
                // Interrupted streams: unobserved counts stay NULL in storage; for the cost they count as 0 (a lower bound).
                Optional<ModelPrice> price = prices.findEffective(e.provider(), e.model(), createdAt);
                if (price.isPresent()) {
                    Costs c = CostCalculator.compute(price.get(), e.tokensOriginal(), e.tokensSent(), nz(e.cachedTokens()),
                            nz(e.cacheCreationTokens()), nz(e.outputTokens()));
                    costs = new BigDecimalPair(c.actual(), c.withoutSavings());
                    if (c.approximate() || interrupted) flags.add("approximate_cost");
                    if (pricingTierUnmodeled(e, price.get())) {
                        // The price row is the standard tier; this event may have been billed differently.
                        flags.add("pricing_tier_unmodeled");
                        if (!flags.contains("approximate_cost")) flags.add("approximate_cost");
                    }
                } else {
                    unpriced = true;
                }
                if (e.tokensSent() > e.tokensOriginal()) flags.add("sent_exceeds_original");
            }
        }

        boolean inserted = events.insertIfAbsent(projectId, e, tagsJson, createdAt,
                costs == null ? null : costs.actual, costs == null ? null : costs.without, unpriced, flags);
        return inserted ? EventResult.accepted(index, unpriced, flags) : EventResult.duplicate(index);
    }

    private record BigDecimalPair(java.math.BigDecimal actual, java.math.BigDecimal without) {
    }

    /**
     * True when the event's price tier is not modeled: the prompt exceeds the price row's standard size threshold, or the
     * provider reported a service tier (tag service_tier) other than the configured standard tiers. An event with no
     * service_tier tag is treated as standard.
     */
    private boolean pricingTierUnmodeled(EventRequest e, ModelPrice price) {
        if (price.standardMaxInputTokens() != null && e.tokensSent() > price.standardMaxInputTokens()) {
            return true;
        }
        JsonNode tier = e.tags() == null ? null : e.tags().get("service_tier");
        List<String> standard = standardTiers.get(e.provider());
        return tier != null && tier.isTextual() && standard != null && !standard.contains(tier.asText());
    }

    private static long nz(Long v) {
        return v == null ? 0 : v;
    }

    private String checkSemantics(long projectId, EventRequest e, boolean usageUnavailable, boolean interrupted) {
        if (e.projectId() != null && e.projectId() != projectId) {
            return "project_id does not match API key";
        }
        if (usageUnavailable && interrupted) {
            return "usage_unavailable and stream_interrupted are mutually exclusive";
        }
        if (usageUnavailable) {
            if (e.tokensOriginal() != null || e.tokensSent() != null || e.cachedTokens() != null
                    || e.cacheCreationTokens() != null || e.outputTokens() != null || e.reasoningTokens() != null) {
                return "usage_unavailable events must not include token counts";
            }
        } else if (interrupted) {
            // Only observed counts are present; each present count must still be consistent.
            if ((e.tokensSent() == null) != (e.tokensOriginal() == null)) {
                return "tokens_sent and tokens_original must be both present or both absent";
            }
            if (e.tokensSent() == null && (e.cachedTokens() != null || e.cacheCreationTokens() != null)) {
                return "cached_tokens and cache_creation_tokens require tokens_sent";
            }
            if (e.tokensSent() != null && nz(e.cachedTokens()) + nz(e.cacheCreationTokens()) > e.tokensSent()) {
                return "cached_tokens + cache_creation_tokens must be <= tokens_sent";
            }
            if (e.reasoningTokens() != null && (e.outputTokens() == null || e.reasoningTokens() > e.outputTokens())) {
                return "reasoning_tokens must be <= output_tokens";
            }
        } else {
            String missing = java.util.stream.Stream.of(
                            e.tokensOriginal() == null ? "tokens_original" : null,
                            e.tokensSent() == null ? "tokens_sent" : null,
                            e.cachedTokens() == null ? "cached_tokens" : null,
                            e.outputTokens() == null ? "output_tokens" : null)
                    .filter(Objects::nonNull).collect(Collectors.joining(", "));
            if (!missing.isEmpty()) {
                return "required: " + missing;
            }
            long creation = e.cacheCreationTokens() == null ? 0 : e.cacheCreationTokens();
            if (e.cachedTokens() > e.tokensSent()) {
                return "cached_tokens must be <= tokens_sent";
            }
            if (creation > e.tokensSent()) {
                return "cache_creation_tokens must be <= tokens_sent";
            }
            if (e.cachedTokens() + creation > e.tokensSent()) {
                return "cached_tokens + cache_creation_tokens must be <= tokens_sent";
            }
            if (e.reasoningTokens() != null && e.reasoningTokens() > e.outputTokens()) {
                return "reasoning_tokens must be <= output_tokens";
            }
        }
        JsonNode tags = e.tags();
        if (tags != null && !tags.isNull()) {
            if (!tags.isObject()) {
                return "tags must be a JSON object";
            }
            if (tags.size() > MAX_TAG_KEYS) {
                return "tags: at most " + MAX_TAG_KEYS + " keys";
            }
            for (Iterator<JsonNode> it = tags.elements(); it.hasNext(); ) {
                if (!it.next().isTextual()) {
                    return "tags: values must be strings";
                }
            }
        }
        return null;
    }
}
