package com.tep.server.events;

import static org.assertj.core.api.Assertions.assertThat;

import java.math.BigDecimal;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.UUID;

import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.tep.server.IntegrationTestBase;
import com.tep.server.auth.ApiKeyRepository;
import com.tep.server.auth.ApiKeys;
import com.tep.server.auth.ProjectRepository;
import com.tep.server.pricing.ModelPrice;
import com.tep.server.pricing.PriceRepository;

class EventControllerIT extends IntegrationTestBase {

    @org.springframework.boot.test.web.server.LocalServerPort int port;
    @Autowired ObjectMapper mapper;
    @Autowired ProjectRepository projects;
    @Autowired ApiKeyRepository apiKeys;
    @Autowired PriceRepository prices;

    long projectId;
    String key;

    private static BigDecimal d(String s) {
        return s == null ? null : new BigDecimal(s);
    }

    private void price(String model, String write, Instant from) {
        // input $3/M, cached $0.30/M, output $15/M (test numbers)
        prices.upsert(new ModelPrice("anthropic", model, d("3"), d("0.30"), d("15"), d(write), from));
    }

    @BeforeEach
    void setUp() {
        projectId = projects.insert("p1");
        key = ApiKeys.generate();
        apiKeys.insert(projectId, ApiKeys.hash(key), ApiKeys.displayPrefix(key));
        Instant longAgo = Instant.now().minus(Duration.ofDays(30));
        price("m", null, longAgo);
        price("mw", "3.75", longAgo);
    }

    private Map<String, Object> event(UUID id) {
        Map<String, Object> e = new HashMap<>();
        e.put("event_id", id.toString());
        e.put("model", "m");
        e.put("provider", "anthropic");
        e.put("tokens_original", 1_000_000);
        e.put("tokens_sent", 1_000_000);
        e.put("cached_tokens", 800_000);
        e.put("output_tokens", 100_000);
        e.put("reasoning_tokens", 40_000);
        e.put("latency_ms", 120);
        e.put("source", "sdk");
        e.put("user_id", "u1");
        e.put("tags", Map.of("team", "a"));
        e.put("created_at", Instant.now().minus(Duration.ofHours(1)).toString());
        return e;
    }

    private Map<String, Object> event() {
        return event(UUID.randomUUID());
    }

    private ResponseEntity<String> post(String bearer, String rawBody) {
        try {
            java.net.http.HttpRequest.Builder b = java.net.http.HttpRequest.newBuilder(
                            java.net.URI.create("http://127.0.0.1:" + port + "/v1/events"))
                    .header("Content-Type", "application/json")
                    .POST(java.net.http.HttpRequest.BodyPublishers.ofString(rawBody));
            if (bearer != null) b.header("Authorization", "Bearer " + bearer);
            java.net.http.HttpResponse<String> r = java.net.http.HttpClient.newHttpClient()
                    .send(b.build(), java.net.http.HttpResponse.BodyHandlers.ofString());
            return ResponseEntity.status(r.statusCode()).body(r.body());
        } catch (Exception e) {
            throw new IllegalStateException(e);
        }
    }

    private ResponseEntity<String> postEvents(String bearer, List<?> events) throws Exception {
        return post(bearer, mapper.writeValueAsString(Map.of("events", events)));
    }

    private JsonNode body(ResponseEntity<String> r) throws Exception {
        return mapper.readTree(r.getBody());
    }

    private int count() {
        return jdbc.queryForObject("SELECT count(*) FROM events", Integer.class);
    }

    private String firstError(Map<String, Object> e) throws Exception {
        ResponseEntity<String> r = postEvents(key, List.of(e));
        assertThat(r.getStatusCode()).isEqualTo(HttpStatus.MULTI_STATUS);
        assertThat(count()).isZero();
        return body(r).at("/results/0/error").asText();
    }

    @Test
    void validEventIsStoredWithComputedCosts() throws Exception {
        assertThat(postEvents(key, List.of(event())).getStatusCode()).isEqualTo(HttpStatus.OK);
        Map<String, Object> row = jdbc.queryForMap("SELECT * FROM events");
        assertThat((BigDecimal) row.get("cost_actual")).isEqualByComparingTo("2.34"); // 0.6+0.24+1.5
        assertThat((BigDecimal) row.get("cost_without_savings")).isEqualByComparingTo("2.34");
        assertThat(row.get("unpriced")).isEqualTo(false);
        assertThat(((Number) row.get("project_id")).longValue()).isEqualTo(projectId);
    }

    @Test
    void usesPriceEffectiveAtEventTime() throws Exception {
        price("late", null, Instant.now().minus(Duration.ofMinutes(30)));
        Map<String, Object> before = event();
        before.put("model", "late");
        before.put("created_at", Instant.now().minus(Duration.ofHours(1)).toString());
        Map<String, Object> after = event();
        after.put("model", "late");
        after.put("created_at", Instant.now().minus(Duration.ofMinutes(10)).toString());

        JsonNode b = body(postEvents(key, List.of(before, after)));
        assertThat(b.at("/results/0/unpriced").asBoolean()).isTrue();
        assertThat(b.at("/results/1/unpriced").asBoolean()).isFalse();
        assertThat(jdbc.queryForObject("SELECT count(*) FROM events WHERE unpriced AND cost_actual IS NULL", Integer.class)).isEqualTo(1);
    }

    @Test
    void savingsPriceRemovedTokensAtInputRate() throws Exception {
        Map<String, Object> e = event();
        e.put("cached_tokens", 0);
        e.put("tokens_sent", 500_000);
        e.put("technique_applied", "tool-output-compression");
        postEvents(key, List.of(e));
        Map<String, Object> row = jdbc.queryForMap("SELECT cost_actual, cost_without_savings FROM events");
        assertThat((BigDecimal) row.get("cost_actual")).isEqualByComparingTo("3");
        assertThat((BigDecimal) row.get("cost_without_savings")).isEqualByComparingTo("4.5");
    }

    @Test
    void sentExceedingOriginalIsAcceptedFlaggedWithNegativeSavings() throws Exception {
        Map<String, Object> e = event();
        e.put("cached_tokens", 0);
        e.put("tokens_original", 500_000);
        e.put("tokens_sent", 600_000);
        ResponseEntity<String> r = postEvents(key, List.of(e));
        assertThat(r.getStatusCode()).isEqualTo(HttpStatus.OK);
        assertThat(body(r).at("/results/0/data_quality/0").asText()).isEqualTo("sent_exceeds_original");
        Map<String, Object> row = jdbc.queryForMap("SELECT cost_actual, cost_without_savings, data_quality::text AS dq FROM events");
        assertThat((BigDecimal) row.get("cost_without_savings")).isLessThan((BigDecimal) row.get("cost_actual"));
        assertThat((String) row.get("dq")).contains("sent_exceeds_original");
    }

    @Test
    void cacheCreationWithoutWritePriceIsApproximate() throws Exception {
        Map<String, Object> e = event();
        e.put("cached_tokens", 0);
        e.put("cache_creation_tokens", 200_000);
        postEvents(key, List.of(e));
        Map<String, Object> row = jdbc.queryForMap("SELECT cost_actual, data_quality::text AS dq FROM events");
        assertThat((BigDecimal) row.get("cost_actual")).isEqualByComparingTo("4.5"); // all input at $3, + 1.5 output
        assertThat((String) row.get("dq")).contains("approximate_cost");
    }

    @Test
    void cacheCreationIsAlwaysApproximateEvenWithAWritePrice() throws Exception {
        Map<String, Object> e = event();
        e.put("model", "mw");
        e.put("cached_tokens", 0);
        e.put("cache_creation_tokens", 200_000);
        postEvents(key, List.of(e));
        Map<String, Object> row = jdbc.queryForMap("SELECT cost_actual, data_quality::text AS dq FROM events");
        assertThat((BigDecimal) row.get("cost_actual")).isEqualByComparingTo("4.65"); // 800k*3 + 200k*3.75 + 100k*15
        // the write retention tier (5m/1h) is not modeled, so the rate may be wrong
        assertThat((String) row.get("dq")).contains("approximate_cost");
    }

    private String flagsFor(Map<String, Object> e) throws Exception {
        assertThat(postEvents(key, List.of(e)).getStatusCode()).isEqualTo(HttpStatus.OK);
        return jdbc.queryForObject("SELECT data_quality::text FROM events", String.class);
    }

    @Test
    void promptAboveTheStandardThresholdIsFlaggedAsUnmodeledPricingTier() throws Exception {
        prices.upsert(new ModelPrice("anthropic", "longctx", d("3"), d("0.30"), d("15"), null,
                Instant.now().minus(Duration.ofDays(30)), 100_000L));
        Map<String, Object> over = event();
        over.put("model", "longctx");
        over.put("cached_tokens", 0);
        over.put("tokens_original", 100_001);
        over.put("tokens_sent", 100_001);
        assertThat(flagsFor(over)).contains("pricing_tier_unmodeled").contains("approximate_cost");
        jdbc.execute("TRUNCATE events");
        Map<String, Object> atLimit = event();
        atLimit.put("model", "longctx");
        atLimit.put("cached_tokens", 0);
        atLimit.put("tokens_original", 100_000);
        atLimit.put("tokens_sent", 100_000);
        assertThat(flagsFor(atLimit)).doesNotContain("pricing_tier_unmodeled").doesNotContain("approximate_cost");
    }

    @Test
    void nonStandardServiceTierIsFlaggedUsingTheDocumentedStandardValues() throws Exception {
        for (String tier : List.of("priority", "batch")) {
            jdbc.execute("TRUNCATE events");
            Map<String, Object> e = event();
            e.put("tags", Map.of("service_tier", tier));
            assertThat(flagsFor(e)).as("anthropic " + tier).contains("pricing_tier_unmodeled").contains("approximate_cost");
        }
        jdbc.execute("TRUNCATE events");
        Map<String, Object> standard = event();
        standard.put("tags", Map.of("service_tier", "standard"));
        assertThat(flagsFor(standard)).doesNotContain("pricing_tier_unmodeled");
        jdbc.execute("TRUNCATE events");
        assertThat(flagsFor(event())).as("no tier reported is treated as standard").doesNotContain("pricing_tier_unmodeled");

        // OpenAI: 'default' is standard pricing; flex/priority/scale/fast/auto are not
        prices.upsert(new ModelPrice("openai", "gpt-x", d("3"), d("0.30"), d("15"), null, Instant.now().minus(Duration.ofDays(30))));
        for (var c : Map.of("default", false, "flex", true, "priority", true, "auto", true).entrySet()) {
            jdbc.execute("TRUNCATE events");
            Map<String, Object> e = event();
            e.put("provider", "openai");
            e.put("model", "gpt-x");
            e.put("tags", Map.of("service_tier", c.getKey()));
            String flags = flagsFor(e);
            assertThat(flags.contains("pricing_tier_unmodeled")).as("openai " + c.getKey()).isEqualTo(c.getValue());
        }
    }

    @Test
    void unpricedEventsAreNotFlaggedForPricingTiers() throws Exception {
        Map<String, Object> e = event();
        e.put("model", "no-such-model");
        e.put("tags", Map.of("service_tier", "priority"));
        assertThat(flagsFor(e)).doesNotContain("pricing_tier_unmodeled");
    }

    @Test
    void usageUnavailableStoresNullCountsAndNoCost() throws Exception {
        Map<String, Object> e = event();
        for (String f : List.of("tokens_original", "tokens_sent", "cached_tokens", "output_tokens", "reasoning_tokens")) e.remove(f);
        e.put("usage_unavailable", true);
        assertThat(postEvents(key, List.of(e)).getStatusCode()).isEqualTo(HttpStatus.OK);
        Map<String, Object> row = jdbc.queryForMap("SELECT tokens_sent, cost_actual, unpriced, data_quality::text AS dq FROM events");
        assertThat(row.get("tokens_sent")).isNull();
        assertThat(row.get("cost_actual")).isNull();
        assertThat(row.get("unpriced")).isEqualTo(false);
        assertThat((String) row.get("dq")).contains("usage_unavailable");
    }

    @Test
    void interruptedStreamWithPartialCountsKeepsObservedCountsAndIsApproximate() throws Exception {
        Map<String, Object> e = event();
        e.remove("output_tokens");
        e.remove("reasoning_tokens");
        e.put("cached_tokens", 0);
        e.put("stream_interrupted", true);
        ResponseEntity<String> r = postEvents(key, List.of(e));
        assertThat(r.getStatusCode()).isEqualTo(HttpStatus.OK);
        Map<String, Object> row = jdbc.queryForMap(
                "SELECT output_tokens, tokens_sent, cost_actual, unpriced, data_quality::text AS dq FROM events");
        assertThat(row.get("output_tokens")).isNull();                         // unobserved stays NULL, never estimated
        assertThat(((Number) row.get("tokens_sent")).longValue()).isEqualTo(1_000_000);
        assertThat((BigDecimal) row.get("cost_actual")).isEqualByComparingTo("3"); // input only: lower bound
        assertThat((String) row.get("dq")).contains("stream_interrupted").contains("approximate_cost");
        assertThat(row.get("unpriced")).isEqualTo(false);
    }

    @Test
    void interruptedStreamWithNothingObservedStoresNullsAndNoCost() throws Exception {
        Map<String, Object> e = event();
        for (String f : List.of("tokens_original", "tokens_sent", "cached_tokens", "output_tokens", "reasoning_tokens")) e.remove(f);
        e.put("stream_interrupted", true);
        assertThat(postEvents(key, List.of(e)).getStatusCode()).isEqualTo(HttpStatus.OK);
        Map<String, Object> row = jdbc.queryForMap("SELECT tokens_sent, cost_actual, unpriced, data_quality::text AS dq FROM events");
        assertThat(row.get("tokens_sent")).isNull();
        assertThat(row.get("cost_actual")).isNull();
        assertThat(row.get("unpriced")).isEqualTo(false);
        assertThat((String) row.get("dq")).contains("stream_interrupted").doesNotContain("usage_unavailable").doesNotContain("approximate_cost");
    }

    @Test
    void interruptedStreamRulesAreEnforced() throws Exception {
        Map<String, Object> both = event();
        both.put("stream_interrupted", true);
        both.put("usage_unavailable", true);
        assertThat(firstError(both)).contains("mutually exclusive");
        Map<String, Object> half = event();
        half.put("stream_interrupted", true);
        half.remove("tokens_original");
        assertThat(firstError(half)).contains("tokens_sent and tokens_original");
        Map<String, Object> reasoningWithoutOutput = event();
        reasoningWithoutOutput.put("stream_interrupted", true);
        reasoningWithoutOutput.remove("output_tokens");
        assertThat(firstError(reasoningWithoutOutput)).contains("reasoning_tokens");
    }

    @Test
    void usageUnavailableMustNotCarryCounts() throws Exception {
        Map<String, Object> e = event();
        e.put("usage_unavailable", true);
        assertThat(firstError(e)).contains("usage_unavailable");
    }

    @Test
    void missingCountsWithoutUsageUnavailableAreRejected() throws Exception {
        Map<String, Object> e = event();
        e.remove("tokens_sent");
        assertThat(firstError(e)).contains("tokens_sent");
    }

    @Test
    void clientTimestampOutsideSkewIsReplacedAndFlagged() throws Exception {
        Map<String, Object> old = event();
        old.put("created_at", Instant.now().minus(Duration.ofDays(3)).toString());
        Map<String, Object> future = event();
        future.put("created_at", Instant.now().plus(Duration.ofHours(1)).toString());
        Map<String, Object> ok = event();
        ok.put("created_at", Instant.now().minus(Duration.ofHours(23)).toString());
        body(postEvents(key, List.of(old, future, ok)));
        assertThat(jdbc.queryForObject("SELECT count(*) FROM events WHERE 'timestamp_out_of_range' = ANY(data_quality)", Integer.class)).isEqualTo(2);
        assertThat(jdbc.queryForObject("SELECT count(*) FROM events WHERE created_at > now() - interval '5 minutes'", Integer.class)).isEqualTo(2);
    }

    @Test
    void unknownFieldsAreIgnoredAndCounted() throws Exception {
        Map<String, Object> e = event();
        e.put("future_field", "x");
        e.put("another", 1);
        ResponseEntity<String> r = postEvents(key, List.of(e));
        assertThat(r.getStatusCode()).isEqualTo(HttpStatus.OK);
        assertThat(body(r).get("ignored_unknown_fields").asInt()).isEqualTo(2);
        assertThat(count()).isEqualTo(1);
    }

    @Test
    void costFieldsAreRejected() throws Exception {
        Map<String, Object> a = event();
        a.put("cost_actual", 1.0);
        assertThat(firstError(a)).contains("cost_actual");
        Map<String, Object> b = event();
        b.put("cost_without_savings", 1.0);
        assertThat(firstError(b)).contains("cost_without_savings");
    }

    @Test
    void impossibleCountsAreRejected() throws Exception {
        Map<String, Object> cached = event();
        cached.put("cached_tokens", 1_000_001);
        assertThat(firstError(cached)).contains("cached_tokens");
        Map<String, Object> creation = event();
        creation.put("cache_creation_tokens", 1_000_001);
        assertThat(firstError(creation)).contains("cache_creation_tokens");
        Map<String, Object> sum = event();
        sum.put("cached_tokens", 600_000);
        sum.put("cache_creation_tokens", 600_000);
        assertThat(firstError(sum)).contains("cache_creation_tokens");
        Map<String, Object> reasoning = event();
        reasoning.put("reasoning_tokens", 100_001);
        assertThat(firstError(reasoning)).contains("reasoning_tokens");
        Map<String, Object> negative = event();
        negative.put("output_tokens", -1);
        assertThat(firstError(negative)).contains("output_tokens");
    }

    @Test
    void tagRulesAreEnforced() throws Exception {
        Map<String, Object> arr = event();
        arr.put("tags", List.of("x"));
        assertThat(firstError(arr)).contains("tags");
        Map<String, Object> nonString = event();
        nonString.put("tags", Map.of("k", 1));
        assertThat(firstError(nonString)).contains("strings");
        Map<String, Object> many = event();
        Map<String, String> tags = new LinkedHashMap<>();
        for (int i = 0; i < 21; i++) tags.put("k" + i, "v");
        many.put("tags", tags);
        assertThat(firstError(many)).contains("20");
        Map<String, Object> big = event();
        big.put("tags", Map.of("k", "x".repeat(3000)));
        assertThat(firstError(big)).contains("bytes");
    }

    @Test
    void missingOrBadKeyIs401AndNothingStored() throws Exception {
        assertThat(postEvents(null, List.of(event())).getStatusCode()).isEqualTo(HttpStatus.UNAUTHORIZED);
        assertThat(postEvents("tep_wrong", List.of(event())).getStatusCode()).isEqualTo(HttpStatus.UNAUTHORIZED);
        assertThat(count()).isZero();
    }

    @Test
    void revokedKeyIs401() throws Exception {
        jdbc.update("UPDATE api_keys SET revoked_at = now()");
        assertThat(postEvents(key, List.of(event())).getStatusCode()).isEqualTo(HttpStatus.UNAUTHORIZED);
    }

    @Test
    void malformedJsonIs400() {
        assertThat(post(key, "{not json").getStatusCode()).isEqualTo(HttpStatus.BAD_REQUEST);
        assertThat(post(key, "{\"nope\":1}").getStatusCode()).isEqualTo(HttpStatus.BAD_REQUEST);
    }

    @Test
    void emptyAndOversizedBatchesAre400() throws Exception {
        assertThat(postEvents(key, List.of()).getStatusCode()).isEqualTo(HttpStatus.BAD_REQUEST);
        List<Object> big = new ArrayList<>();
        for (int i = 0; i < 501; i++) big.add(event());
        assertThat(postEvents(key, big).getStatusCode()).isEqualTo(HttpStatus.BAD_REQUEST);
        assertThat(count()).isZero();
    }

    @Test
    void partialBatchReturns207WithPerEventErrorsAndKeepsValidOnes() throws Exception {
        Map<String, Object> missing = event();
        missing.remove("model");
        Map<String, Object> badCached = event();
        badCached.put("cached_tokens", 2_000_000);

        ResponseEntity<String> r = postEvents(key, List.of(event(), badCached, missing));
        assertThat(r.getStatusCode()).isEqualTo(HttpStatus.MULTI_STATUS);
        JsonNode b = body(r);
        assertThat(b.get("accepted").asInt()).isEqualTo(1);
        assertThat(b.get("failed").asInt()).isEqualTo(2);
        assertThat(b.at("/results/1/index").asInt()).isEqualTo(1);
        assertThat(b.at("/results/1/error").asText()).contains("cached_tokens");
        assertThat(b.at("/results/2/error").asText()).contains("model");
        assertThat(count()).isEqualTo(1);
    }

    @Test
    void invalidTypeErrorDoesNotEchoValue() throws Exception {
        Map<String, Object> e = event();
        e.put("tokens_sent", "secret prompt text");
        assertThat(firstError(e)).contains("tokens_sent").doesNotContain("secret prompt text");
    }

    @Test
    void duplicateEventIdIsAcceptedNotDoubleCounted() throws Exception {
        UUID id = UUID.randomUUID();
        postEvents(key, List.of(event(id)));
        ResponseEntity<String> r = postEvents(key, List.of(event(id)));
        assertThat(r.getStatusCode()).isEqualTo(HttpStatus.OK);
        JsonNode b = body(r);
        assertThat(b.get("duplicates").asInt()).isEqualTo(1);
        assertThat(b.at("/results/0/status").asText()).isEqualTo("accepted (duplicate)");
        assertThat(count()).isEqualTo(1);
    }

    @Test
    void sameEventIdInAnotherProjectIsNotADuplicate() throws Exception {
        UUID id = UUID.randomUUID();
        postEvents(key, List.of(event(id)));
        long p2 = projects.insert("p2");
        String key2 = ApiKeys.generate();
        apiKeys.insert(p2, ApiKeys.hash(key2), ApiKeys.displayPrefix(key2));
        postEvents(key2, List.of(event(id)));
        assertThat(count()).isEqualTo(2);
    }

    @Test
    void projectIdMismatchIsPerEventError() throws Exception {
        Map<String, Object> e = event();
        e.put("project_id", projectId + 99);
        assertThat(firstError(e)).contains("project_id");
    }

    @Test
    void reasoningTokensAndCreatedAtAreOptional() throws Exception {
        Map<String, Object> e = event();
        e.remove("reasoning_tokens");
        e.remove("tags");
        e.remove("created_at");
        assertThat(postEvents(key, List.of(e)).getStatusCode()).isEqualTo(HttpStatus.OK);
        assertThat(jdbc.queryForObject("SELECT reasoning_tokens FROM events", Long.class)).isNull();
    }
}
