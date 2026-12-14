package com.tep.server.reporting;

import static com.tep.server.TestData.ev;
import static org.assertj.core.api.Assertions.assertThat;

import java.math.BigDecimal;
import java.util.List;

import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.web.server.LocalServerPort;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.tep.server.IntegrationTestBase;
import com.tep.server.TestData;
import com.tep.server.TestHttp;
import com.tep.server.auth.ApiKeyRepository;
import com.tep.server.auth.ProjectRepository;
import com.tep.server.auth.ApiKeys;

class ReportingIT extends IntegrationTestBase {

    @LocalServerPort int port;
    @Autowired ObjectMapper mapper;
    @Autowired ProjectRepository projects;
    @Autowired ApiKeyRepository apiKeys;
    @Autowired ReportingService service;

    TestData data;
    TestHttp http;
    long pA, pB;
    String readA, readB, ingestA;

    static final String Q = "?from=2025-03-01&to=2025-03-03";

    @BeforeEach
    void seed() {
        data = new TestData(jdbc, projects, apiKeys);
        http = new TestHttp(port, false);
        pA = data.project("A");
        pB = data.project("B");
        readA = data.key(pA, ApiKeys.READ);
        readB = data.key(pB, ApiKeys.READ);
        ingestA = data.key(pA, ApiKeys.INGEST);

        data.insert(ev(pA).user("alice").source("claude-code").tokens(1000L, 1000L, 400L, 100L).cost("0.0100", "0.0100").at("2025-03-01T10:00:00Z"));
        data.insert(ev(pA).model("openai", "m2").user("bob").source("sdk").tokens(2000L, 2000L, 0L, 200L).cost("0.0200", "0.0200").at("2025-03-01T23:59:59Z"));
        // day boundary + real savings: 500 tokens, $0.0150
        data.insert(ev(pA).user("alice").source("claude-code").tokens(1500L, 1000L, 0L, 100L).cost("0.0300", "0.0450").technique("tool-output-compression").at("2025-03-02T00:00:00Z"));
        // sent exceeds original: negative savings are included (-200 tokens, -$0.0100)
        data.insert(ev(pA).user("bob").source("sdk").tokens(1000L, 1200L, 0L, 50L).cost("0.0400", "0.0300").technique("x").flags("sent_exceeds_original").at("2025-03-02T12:00:00Z"));
        // unpriced: NULL costs
        data.insert(ev(pA).model("openai", "mystery").user("alice").source("sdk").tokens(500L, 500L, 0L, 10L).unpriced().at("2025-03-02T13:00:00Z"));
        // usage unavailable: NULL counts and costs
        data.insert(ev(pA).user("alice").source("claude-code").flags("usage_unavailable").at("2025-03-03T09:00:00Z"));
        // stream interrupted with a technique set: excluded from savings, cost kept (approximate lower bound)
        data.insert(ev(pA).user("bob").source("sdk").tokens(800L, 800L, 0L, null).cost("0.0024", "0.0024").technique("tool-output-compression").flags("stream_interrupted", "approximate_cost").at("2025-03-03T10:00:00Z"));
        // approximate cost (cache writes at input rate)
        data.insert(ev(pA).user("alice").source("claude-code").tokens(1000L, 1000L, 0L, 100L).creation(200).cost("0.0050", "0.0050").flags("approximate_cost").at("2025-03-03T11:00:00Z"));
        data.insert(ev(pA).model("openai", "m2").user("bob").source("sdk").tokens(100L, 100L, 0L, 10L).cost("0.0010", "0.0010").flags("timestamp_out_of_range").at("2025-03-03T12:00:00Z"));
        // outside the range (one second before and exactly at the end)
        data.insert(ev(pA).tokens(1L, 1L, 0L, 1L).cost("99", "99").at("2025-02-28T23:59:59Z"));
        data.insert(ev(pA).tokens(1L, 1L, 0L, 1L).cost("99", "99").at("2025-03-04T00:00:00Z"));
        // another project: must never be visible to project A
        data.insert(ev(pB).user("other-dev").source("other-src").tokens(100L, 100L, 0L, 1L).cost("5", "5").at("2025-03-02T10:00:00Z"));
    }

    private JsonNode json(String path, String key) throws Exception {
        TestHttp.Resp r = http.get(path, key);
        assertThat(r.status()).as(path + " -> " + r.body()).isEqualTo(200);
        return mapper.readTree(r.body());
    }

    @Test
    void summaryAppliesTheAggregationRules() throws Exception {
        JsonNode s = json("/v1/reports/summary" + Q, readA);
        assertThat(s.get("events").asInt()).isEqualTo(9);
        assertThat(s.get("spend").decimalValue()).isEqualByComparingTo("0.1084");          // NULL costs excluded
        assertThat(s.get("tokens_sent").asLong()).isEqualTo(7600);                          // NULL counts excluded
        assertThat(s.get("tokens_cached").asLong()).isEqualTo(400);
        assertThat(s.get("tokens_output").asLong()).isEqualTo(570);
        assertThat(s.get("cache_hit_rate").decimalValue()).isEqualByComparingTo("0.052632"); // 400 / 7600
        // savings: only technique events with complete data; negative included; interrupted excluded
        assertThat(s.get("tokens_saved").asLong()).isEqualTo(300);                          // 500 - 200
        assertThat(s.get("dollars_saved").decimalValue()).isEqualByComparingTo("0.0050");   // 0.0150 - 0.0100
        assertThat(s.get("savings_events").asInt()).isEqualTo(2);
        JsonNode q = s.get("quality");
        assertThat(q.get("unpriced").asInt()).isEqualTo(1);
        assertThat(q.get("usage_unavailable").asInt()).isEqualTo(1);
        assertThat(q.get("stream_interrupted").asInt()).isEqualTo(1);
        assertThat(q.get("approximate_cost").asInt()).isEqualTo(2);
        assertThat(q.get("sent_exceeds_original").asInt()).isEqualTo(1);
        assertThat(q.get("timestamp_out_of_range").asInt()).isEqualTo(1);
        assertThat(q.get("pricing_tier_unmodeled").asInt()).isZero();
    }

    @Test
    void interruptedStreamFiguresAreLabelledLowerBound() throws Exception {
        JsonNode s = json("/v1/reports/summary" + Q, readA);
        assertThat(s.get("lower_bound").asBoolean()).isTrue();
        assertThat(s.get("lower_bound_events").asInt()).isEqualTo(1);
        assertThat(s.get("lower_bound_spend").decimalValue()).isEqualByComparingTo("0.0024"); // the interrupted event's cost
        JsonNode days = json("/v1/reports/by-day" + Q, readA);
        assertThat(days.get(0).get("lower_bound_events").asInt()).isZero();
        assertThat(days.get(2).get("lower_bound_events").asInt()).isEqualTo(1);
        JsonNode users = json("/v1/reports/by-user" + Q, readA);
        assertThat(users.get(0).get("key").asText()).isEqualTo("bob");
        assertThat(users.get(0).get("lower_bound_events").asInt()).isEqualTo(1);
        assertThat(users.get(1).get("lower_bound_events").asInt()).isZero();
        // a range without interrupted streams is not labelled
        JsonNode clean = json("/v1/reports/summary?from=2025-03-01&to=2025-03-02", readA);
        assertThat(clean.get("lower_bound").asBoolean()).isFalse();
        assertThat(clean.get("lower_bound_events").asInt()).isZero();
    }

    @Test
    void pricingTierUnmodeledEventsAreCounted() throws Exception {
        data.insert(ev(pB).tokens(10L, 10L, 0L, 1L).cost("1", "1").flags("pricing_tier_unmodeled", "approximate_cost").at("2025-03-02T10:00:00Z"));
        JsonNode q = json("/v1/reports/summary?from=2025-03-02&to=2025-03-02", readB).get("quality");
        assertThat(q.get("pricing_tier_unmodeled").asInt()).isEqualTo(1);
        assertThat(q.get("approximate_cost").asInt()).isEqualTo(1);
    }

    @Test
    void moneyIsExactDecimalNotFloat() throws Exception {
        // 0.1 + 0.2 style drift would show up as 0.30000000000000004 with doubles
        data.insert(ev(pB).tokens(1L, 1L, 0L, 1L).cost("0.1", "0.1").at("2025-03-03T01:00:00Z"));
        data.insert(ev(pB).tokens(1L, 1L, 0L, 1L).cost("0.2", "0.2").at("2025-03-03T02:00:00Z"));
        JsonNode s = json("/v1/reports/summary?from=2025-03-03&to=2025-03-03", readB);
        assertThat(s.get("spend").decimalValue()).isEqualByComparingTo("0.3");
        assertThat(s.get("spend").decimalValue().toPlainString()).doesNotContain("0000000000");
    }

    @Test
    void byDayUsesUtcBoundaries() throws Exception {
        JsonNode d = json("/v1/reports/by-day" + Q, readA);
        assertThat(d).hasSize(3);
        assertThat(d.get(0).get("day").asText()).isEqualTo("2025-03-01");
        assertThat(d.get(0).get("events").asInt()).isEqualTo(2);                  // 23:59:59 stays on the 1st
        assertThat(d.get(0).get("spend").decimalValue()).isEqualByComparingTo("0.03");
        assertThat(d.get(1).get("events").asInt()).isEqualTo(3);                  // 00:00:00 starts the 2nd
        assertThat(d.get(1).get("spend").decimalValue()).isEqualByComparingTo("0.07");
        assertThat(d.get(1).get("dollars_saved").decimalValue()).isEqualByComparingTo("0.005");
        assertThat(d.get(2).get("spend").decimalValue()).isEqualByComparingTo("0.0084");
        assertThat(d.get(2).get("tokens_sent").asLong()).isEqualTo(1900);
    }

    @Test
    void groupsByDeveloperSourceAndModel() throws Exception {
        JsonNode users = json("/v1/reports/by-user" + Q, readA);
        assertThat(users.get(0).get("key").asText()).isEqualTo("bob");            // sorted by spend desc
        assertThat(users.get(0).get("spend").decimalValue()).isEqualByComparingTo("0.0634");
        assertThat(users.get(0).get("events").asInt()).isEqualTo(4);
        assertThat(users.get(1).get("key").asText()).isEqualTo("alice");
        assertThat(users.get(1).get("spend").decimalValue()).isEqualByComparingTo("0.045");
        assertThat(users.get(1).get("events").asInt()).isEqualTo(5);

        JsonNode sources = json("/v1/reports/by-source" + Q, readA);
        assertThat(sources.get(0).get("key").asText()).isEqualTo("sdk");
        assertThat(sources.get(1).get("key").asText()).isEqualTo("claude-code");

        JsonNode models = json("/v1/reports/by-model" + Q, readA);
        assertThat(models.get(0).get("key").asText()).isEqualTo("anthropic/m1");
        assertThat(models.get(0).get("spend").decimalValue()).isEqualByComparingTo("0.0874");
        assertThat(models.get(2).get("key").asText()).isEqualTo("openai/mystery");
        assertThat(models.get(2).get("spend").decimalValue()).isEqualByComparingTo("0");
    }

    @Test
    void largestRequestsAreGroupedByModelAndSource() throws Exception {
        JsonNode l = json("/v1/reports/largest-requests" + Q, readA);
        assertThat(l.get(0).get("model").asText()).isEqualTo("m2");
        assertThat(l.get(0).get("source").asText()).isEqualTo("sdk");
        assertThat(l.get(0).get("requests").asInt()).isEqualTo(2);
        assertThat(l.get(0).get("avg_tokens_sent").asLong()).isEqualTo(1050);
        assertThat(l.get(0).get("max_tokens_sent").asLong()).isEqualTo(2000);
        assertThat(l.get(0).get("avg_output_tokens").asLong()).isEqualTo(105);
    }

    @Test
    void onlyTop50AreListedAndTheRestAreGroupedAsOther() throws Exception {
        for (int i = 1; i <= 55; i++) {
            data.insert(ev(pB).user("dev-" + String.format("%02d", i)).tokens(10L, 10L, 0L, 1L)
                    .cost(i + ".00", i + ".00").at("2025-03-05T10:00:00Z"));
        }
        JsonNode users = json("/v1/reports/by-user?from=2025-03-05&to=2025-03-05", readB);
        assertThat(users).hasSize(51);
        assertThat(users.get(0).get("key").asText()).isEqualTo("dev-55");
        assertThat(users.get(49).get("key").asText()).isEqualTo("dev-06");
        JsonNode other = users.get(50);
        assertThat(other.get("key").asText()).isEqualTo("Other");
        assertThat(other.get("other").asBoolean()).isTrue();
        assertThat(other.get("events").asInt()).isEqualTo(5);
        assertThat(other.get("spend").decimalValue()).isEqualByComparingTo("15.00"); // 1+2+3+4+5
        assertThat(other.get("tokens_sent").asLong()).isEqualTo(50);
    }

    @Test
    void projectIsolationComesFromTheKeyNotFromParameters() throws Exception {
        JsonNode users = json("/v1/reports/by-user" + Q, readA);
        assertThat(users.toString()).doesNotContain("other-dev");
        // a forged project parameter is ignored
        JsonNode forged = json("/v1/reports/by-user" + Q + "&project=" + pB + "&project_id=" + pB, readA);
        assertThat(forged.toString()).doesNotContain("other-dev");
        JsonNode b = json("/v1/reports/by-user" + Q, readB);
        assertThat(b).hasSize(1);
        assertThat(b.get(0).get("key").asText()).isEqualTo("other-dev");
        assertThat(json("/v1/reports/summary" + Q, readB).get("events").asInt()).isEqualTo(1);
    }

    @Test
    void rangeIsCappedAt366DaysAndValidated() {
        assertThat(http.get("/v1/reports/summary?from=2024-01-01&to=2025-01-01", readA).status()).isEqualTo(400); // 367 days
        assertThat(http.get("/v1/reports/summary?from=2024-01-01&to=2024-12-31", readA).status()).isEqualTo(200); // 366 days
        assertThat(http.get("/v1/reports/summary?from=2025-03-03&to=2025-03-01", readA).status()).isEqualTo(400);
        assertThat(http.get("/v1/reports/summary?from=not-a-date", readA).status()).isEqualTo(400);
    }

    @Test
    void defaultRangeIsTheLast30DaysInclusiveOfToday() {
        var r = service.range(null, null);
        assertThat(java.time.temporal.ChronoUnit.DAYS.between(r.from(), r.to()) + 1).isEqualTo(30);
        assertThat(r.to()).isEqualTo(java.time.LocalDate.now(java.time.ZoneOffset.UTC));
    }

    @Test
    void emptyRangeReturnsZerosNotErrors() throws Exception {
        JsonNode s = json("/v1/reports/summary?from=2020-01-01&to=2020-01-02", readA);
        assertThat(s.get("events").asInt()).isZero();
        assertThat(s.get("spend").decimalValue()).isEqualByComparingTo(BigDecimal.ZERO);
        assertThat(s.get("cache_hit_rate").isNull()).isTrue();
        assertThat(json("/v1/reports/by-user?from=2020-01-01&to=2020-01-02", readA)).isEmpty();
    }

    @Test
    void keyScopesAreEnforced() throws Exception {
        // ingest key cannot read reports; read key cannot ingest; neither works without a key
        assertThat(http.get("/v1/reports/summary" + Q, ingestA).status()).isEqualTo(403);
        assertThat(http.postJson("/v1/events", "{\"events\":[]}", readA).status()).isEqualTo(403);
        assertThat(http.get("/v1/reports/summary" + Q, null).status()).isEqualTo(401);
        assertThat(http.get("/v1/reports/summary" + Q, "tepr_wrong").status()).isEqualTo(401);
        assertThat(http.get("/v1/reports/summary" + Q, readA).status()).isEqualTo(200);
        assertThat(http.postJson("/v1/events", "{\"events\":[]}", ingestA).status()).isEqualTo(400); // authorised, empty batch
    }

    @Test
    void revokedReadKeyIsRejected() {
        jdbc.update("UPDATE api_keys SET revoked_at = now() WHERE key_hash = ?", ApiKeys.hash(readA));
        assertThat(http.get("/v1/reports/summary" + Q, readA).status()).isEqualTo(401);
    }
}
