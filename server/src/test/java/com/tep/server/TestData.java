package com.tep.server;

import java.math.BigDecimal;
import java.sql.Timestamp;
import java.time.Instant;

import org.springframework.jdbc.core.JdbcTemplate;

import com.tep.server.auth.ApiKeyRepository;
import com.tep.server.auth.ApiKeys;
import com.tep.server.auth.ProjectRepository;

/** Direct-SQL event seeding and key creation for tests (bypasses ingestion so values are exact). */
public class TestData {

    private final JdbcTemplate jdbc;
    private final ProjectRepository projects;
    private final ApiKeyRepository keys;

    public TestData(JdbcTemplate jdbc, ProjectRepository projects, ApiKeyRepository keys) {
        this.jdbc = jdbc;
        this.projects = projects;
        this.keys = keys;
    }

    public long project(String name) {
        return projects.insert(name);
    }

    public String key(long project, String scope) {
        String k = ApiKeys.generate(scope);
        keys.insert(project, ApiKeys.hash(k), ApiKeys.displayPrefix(k), scope);
        return k;
    }

    /** Fluent event builder with sensible defaults; unset counts stay NULL. */
    public static class Ev {
        long project;
        String provider = "anthropic", model = "m1", user = "alice", source = "claude-code", technique;
        Long original, sent, cached, creation, output, reasoning;
        BigDecimal cost, costWithout;
        boolean unpriced;
        String flags = "";
        Instant at = Instant.parse("2025-03-01T10:00:00Z");

        public Ev project(long p) { project = p; return this; }
        public Ev model(String provider, String model) { this.provider = provider; this.model = model; return this; }
        public Ev user(String u) { user = u; return this; }
        public Ev source(String s) { source = s; return this; }
        public Ev tokens(Long original, Long sent, Long cached, Long output) { this.original = original; this.sent = sent; this.cached = cached; this.output = output; return this; }
        public Ev creation(long c) { creation = c; return this; }
        public Ev cost(String actual, String without) { cost = actual == null ? null : new BigDecimal(actual); costWithout = without == null ? null : new BigDecimal(without); return this; }
        public Ev technique(String t) { technique = t; return this; }
        public Ev unpriced() { unpriced = true; return this; }
        public Ev flags(String... f) { flags = String.join(",", f); return this; }
        public Ev at(String iso) { at = Instant.parse(iso); return this; }
    }

    public static Ev ev(long project) {
        return new Ev().project(project);
    }

    public void insert(Ev e) {
        jdbc.update("""
                INSERT INTO events (event_id, project_id, model, provider, tokens_original, tokens_sent, cached_tokens,
                    cache_creation_tokens, output_tokens, reasoning_tokens, cost_actual, cost_without_savings, unpriced,
                    data_quality, latency_ms, source, user_id, tags, technique_applied, created_at)
                VALUES (gen_random_uuid(), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CAST(? AS text[]), 10, ?, ?, '{}'::jsonb, ?, ?)""",
                e.project, e.model, e.provider, e.original, e.sent, e.cached, e.creation, e.output, e.reasoning, e.cost,
                e.costWithout, e.unpriced, "{" + e.flags + "}", e.source, e.user, e.technique, Timestamp.from(e.at));
    }
}
