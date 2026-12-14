package com.tep.server.pricing;

import java.sql.Timestamp;
import java.time.Instant;
import java.util.Optional;

import org.springframework.jdbc.core.simple.JdbcClient;
import org.springframework.stereotype.Repository;

@Repository
public class PriceRepository {

    private final JdbcClient jdbc;

    public PriceRepository(JdbcClient jdbc) {
        this.jdbc = jdbc;
    }

    /** The most recent price whose effective_from is at or before {@code at}. */
    public Optional<ModelPrice> findEffective(String provider, String model, Instant at) {
        return jdbc.sql("""
                SELECT provider, model, input_per_mtok, cached_input_per_mtok, output_per_mtok, cache_write_per_mtok, effective_from,
                       standard_max_input_tokens
                FROM model_prices
                WHERE provider = :provider AND model = :model AND effective_from <= :at
                ORDER BY effective_from DESC
                LIMIT 1
                """)
                .param("provider", provider)
                .param("model", model)
                .param("at", Timestamp.from(at))
                .query((rs, n) -> new ModelPrice(
                        rs.getString("provider"),
                        rs.getString("model"),
                        rs.getBigDecimal("input_per_mtok"),
                        rs.getBigDecimal("cached_input_per_mtok"),
                        rs.getBigDecimal("output_per_mtok"),
                        rs.getBigDecimal("cache_write_per_mtok"),
                        rs.getTimestamp("effective_from").toInstant(),
                        (Long) rs.getObject("standard_max_input_tokens")))
                .optional();
    }

    public void upsert(ModelPrice p) {
        jdbc.sql("""
                INSERT INTO model_prices (provider, model, input_per_mtok, cached_input_per_mtok, output_per_mtok, cache_write_per_mtok, effective_from,
                    standard_max_input_tokens)
                VALUES (:provider, :model, :input, :cached, :output, :write, :from, :maxIn)
                ON CONFLICT (provider, model, effective_from) DO UPDATE SET
                    input_per_mtok = EXCLUDED.input_per_mtok,
                    cached_input_per_mtok = EXCLUDED.cached_input_per_mtok,
                    output_per_mtok = EXCLUDED.output_per_mtok,
                    cache_write_per_mtok = EXCLUDED.cache_write_per_mtok,
                    standard_max_input_tokens = EXCLUDED.standard_max_input_tokens
                """)
                .param("provider", p.provider())
                .param("model", p.model())
                .param("input", p.inputPerMtok())
                .param("cached", p.cachedInputPerMtok())
                .param("output", p.outputPerMtok())
                .param("write", p.cacheWritePerMtok())
                .param("from", Timestamp.from(p.effectiveFrom()))
                .param("maxIn", p.standardMaxInputTokens())
                .update();
    }
}
