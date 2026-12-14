package com.tep.server.events;

import java.math.BigDecimal;
import java.sql.Timestamp;
import java.time.Instant;
import java.util.List;

import org.springframework.jdbc.core.simple.JdbcClient;
import org.springframework.stereotype.Repository;

@Repository
public class EventRepository {

    private final JdbcClient jdbc;

    public EventRepository(JdbcClient jdbc) {
        this.jdbc = jdbc;
    }

    /** @return true if inserted, false if (project_id, event_id) already existed. */
    public boolean insertIfAbsent(long projectId, EventRequest e, String tagsJson, Instant createdAt,
                                  BigDecimal costActual, BigDecimal costWithoutSavings, boolean unpriced,
                                  List<String> dataQuality) {
        return jdbc.sql("""
                INSERT INTO events (event_id, project_id, model, provider, tokens_original, tokens_sent,
                    cached_tokens, cache_creation_tokens, output_tokens, reasoning_tokens, cost_actual,
                    cost_without_savings, unpriced, data_quality, latency_ms, source, user_id, tags,
                    technique_applied, created_at)
                VALUES (:eventId, :projectId, :model, :provider, :tokensOriginal, :tokensSent,
                    :cached, :creation, :output, :reasoning, :costActual,
                    :costWithout, :unpriced, CAST(:dq AS text[]), :latency, :source, :userId, CAST(:tags AS jsonb),
                    :technique, :createdAt)
                ON CONFLICT (project_id, event_id) DO NOTHING
                """)
                .param("eventId", e.eventId())
                .param("projectId", projectId)
                .param("model", e.model())
                .param("provider", e.provider())
                .param("tokensOriginal", e.tokensOriginal())
                .param("tokensSent", e.tokensSent())
                .param("cached", e.cachedTokens())
                .param("creation", e.cacheCreationTokens())
                .param("output", e.outputTokens())
                .param("reasoning", e.reasoningTokens())
                .param("costActual", costActual)
                .param("costWithout", costWithoutSavings)
                .param("unpriced", unpriced)
                .param("dq", "{" + String.join(",", dataQuality) + "}")
                .param("latency", e.latencyMs())
                .param("source", e.source())
                .param("userId", e.userId())
                .param("tags", tagsJson)
                .param("technique", e.techniqueApplied())
                .param("createdAt", Timestamp.from(createdAt))
                .update() == 1;
    }
}
