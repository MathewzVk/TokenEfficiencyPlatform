package com.tep.server.reporting;

import java.math.BigDecimal;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Timestamp;
import java.time.Instant;
import java.util.Comparator;
import java.util.List;
import java.util.Map;

import com.tep.server.reporting.Reports.DayRow;
import com.tep.server.reporting.Reports.GroupRow;
import com.tep.server.reporting.Reports.Quality;
import com.tep.server.reporting.Reports.SizeRow;
import com.tep.server.reporting.Reports.Summary;

import org.springframework.jdbc.core.simple.JdbcClient;
import org.springframework.stereotype.Repository;

/**
 * All dashboard SQL. Every query is scoped by :project (taken from the authenticated key/session, never from a request
 * parameter) and a half-open UTC time range [:from, :to). Money stays NUMERIC/BigDecimal.
 * Savings use only events with technique_applied set and complete data: both counts and both costs present, and not
 * usage_unavailable / stream_interrupted. sent_exceeds_original events are included (negative savings stay negative).
 */
@Repository
public class ReportingRepository {

    static final int TOP_N = 50;
    static final int LARGEST_N = 20;

    static final String SCOPE = "project_id = :project AND created_at >= :from AND created_at < :to";

    static final String SAVINGS = """
            technique_applied IS NOT NULL AND tokens_original IS NOT NULL AND tokens_sent IS NOT NULL
            AND cost_actual IS NOT NULL AND cost_without_savings IS NOT NULL
            AND NOT (data_quality && ARRAY['usage_unavailable','stream_interrupted']::text[])""";

    static final String SUMMARY_SQL = """
            SELECT count(*) AS events,
                   sum(cost_actual) AS spend,
                   coalesce(sum(tokens_sent), 0) AS tokens_sent,
                   coalesce(sum(cached_tokens), 0) AS tokens_cached,
                   coalesce(sum(output_tokens), 0) AS tokens_output,
                   coalesce(sum(tokens_original - tokens_sent) FILTER (WHERE %1$s), 0) AS tokens_saved,
                   sum(cost_without_savings - cost_actual) FILTER (WHERE %1$s) AS dollars_saved,
                   count(*) FILTER (WHERE %1$s) AS savings_events,
                   count(*) FILTER (WHERE unpriced) AS unpriced,
                   count(*) FILTER (WHERE 'usage_unavailable' = ANY(data_quality)) AS usage_unavailable,
                   count(*) FILTER (WHERE 'stream_interrupted' = ANY(data_quality)) AS stream_interrupted,
                   count(*) FILTER (WHERE 'approximate_cost' = ANY(data_quality)) AS approximate_cost,
                   count(*) FILTER (WHERE 'sent_exceeds_original' = ANY(data_quality)) AS sent_exceeds_original,
                   count(*) FILTER (WHERE 'timestamp_out_of_range' = ANY(data_quality)) AS timestamp_out_of_range,
                   count(*) FILTER (WHERE 'pricing_tier_unmodeled' = ANY(data_quality)) AS pricing_tier_unmodeled,
                   sum(cost_actual) FILTER (WHERE 'stream_interrupted' = ANY(data_quality)) AS lower_bound_spend,
                   count(*) FILTER (WHERE 'stream_interrupted' = ANY(data_quality)) AS lower_bound_events
            FROM events WHERE %2$s""".formatted(SAVINGS, SCOPE);

    static final String BY_DAY_SQL = """
            SELECT (created_at AT TIME ZONE 'UTC')::date AS day, count(*) AS events, sum(cost_actual) AS spend,
                   coalesce(sum(tokens_sent), 0) AS tokens_sent, coalesce(sum(output_tokens), 0) AS tokens_output,
                   sum(cost_without_savings - cost_actual) FILTER (WHERE %1$s) AS dollars_saved,
                   count(*) FILTER (WHERE 'stream_interrupted' = ANY(data_quality)) AS lower_bound_events
            FROM events WHERE %2$s GROUP BY 1 ORDER BY 1""".formatted(SAVINGS, SCOPE);

    private static final String GROUP_SQL = """
            WITH agg AS (
                SELECT %1$s AS k, count(*) AS events, sum(cost_actual) AS spend,
                       coalesce(sum(tokens_sent), 0) AS tokens_sent, coalesce(sum(cached_tokens), 0) AS tokens_cached,
                       coalesce(sum(output_tokens), 0) AS tokens_output,
                       count(*) FILTER (WHERE 'stream_interrupted' = ANY(data_quality)) AS lower_bound_events
                FROM events WHERE %2$s GROUP BY 1),
            ranked AS (
                SELECT *, row_number() OVER (ORDER BY coalesce(spend, 0) DESC, tokens_sent DESC, k) AS rn FROM agg)
            SELECT k, events, spend, tokens_sent, tokens_cached, tokens_output, lower_bound_events, false AS other
            FROM ranked WHERE rn <= %3$d
            UNION ALL
            SELECT 'Other', sum(events)::bigint, sum(spend), sum(tokens_sent)::bigint, sum(tokens_cached)::bigint,
                   sum(tokens_output)::bigint, sum(lower_bound_events)::bigint, true
            FROM ranked WHERE rn > %3$d HAVING count(*) > 0""";

    static final String BY_MODEL_SQL = GROUP_SQL.formatted("provider || '/' || model", SCOPE, TOP_N);
    static final String BY_USER_SQL = GROUP_SQL.formatted("user_id", SCOPE, TOP_N);
    static final String BY_SOURCE_SQL = GROUP_SQL.formatted("source", SCOPE, TOP_N);

    static final String LARGEST_SQL = """
            SELECT provider, model, source, count(*) AS requests, avg(tokens_sent)::bigint AS avg_sent,
                   max(tokens_sent) AS max_sent, coalesce(avg(output_tokens)::bigint, 0) AS avg_output
            FROM events WHERE %s AND tokens_sent IS NOT NULL
            GROUP BY provider, model, source ORDER BY avg(tokens_sent) DESC LIMIT %d""".formatted(SCOPE, LARGEST_N);

    private final JdbcClient jdbc;

    /**
     * Uses its own JdbcTemplate so a statement timeout (tep.dashboard.query-timeout, default 15s) applies to dashboard
     * queries only, not to ingestion. pgjdbc cancels the statement when the timeout expires.
     */
    public ReportingRepository(javax.sql.DataSource dataSource,
                               @org.springframework.beans.factory.annotation.Value("${tep.dashboard.query-timeout:15s}") java.time.Duration queryTimeout) {
        org.springframework.jdbc.core.JdbcTemplate template = new org.springframework.jdbc.core.JdbcTemplate(dataSource);
        template.setQueryTimeout((int) Math.max(1, queryTimeout.toSeconds()));
        // Postgres reports a cancelled statement as SQLState 57014; surface it as a query timeout (-> HTTP 503 page).
        template.setExceptionTranslator(new org.springframework.jdbc.support.SQLStateSQLExceptionTranslator() {
            @Override
            protected org.springframework.dao.DataAccessException doTranslate(String task, String sql, java.sql.SQLException ex) {
                if ("57014".equals(ex.getSQLState())) {
                    return new org.springframework.dao.QueryTimeoutException(task, ex);
                }
                return super.doTranslate(task, sql, ex);
            }
        });
        this.jdbc = JdbcClient.create(template);
    }

    /** For tests: the timeout-configured client. */
    JdbcClient client() {
        return jdbc;
    }

    private Map<String, Object> params(long project, Instant from, Instant to) {
        return Map.of("project", project, "from", Timestamp.from(from), "to", Timestamp.from(to));
    }

    private static BigDecimal ratio(long num, long den) {
        return den == 0 ? null : BigDecimal.valueOf(num).divide(BigDecimal.valueOf(den), 6, java.math.RoundingMode.HALF_UP);
    }

    private static BigDecimal nz(BigDecimal v) {
        return v == null ? BigDecimal.ZERO : v;
    }

    public Summary summary(long project, Instant from, Instant to, java.time.LocalDate fromDay, java.time.LocalDate toDay) {
        return jdbc.sql(SUMMARY_SQL).params(params(project, from, to)).query((rs, n) -> {
            long sent = rs.getLong("tokens_sent"), cached = rs.getLong("tokens_cached");
            return new Summary(fromDay, toDay, rs.getLong("events"), nz(rs.getBigDecimal("spend")), sent, cached,
                    rs.getLong("tokens_output"), ratio(cached, sent), rs.getLong("tokens_saved"),
                    nz(rs.getBigDecimal("dollars_saved")), rs.getLong("savings_events"),
                    new Quality(rs.getLong("unpriced"), rs.getLong("usage_unavailable"), rs.getLong("stream_interrupted"),
                            rs.getLong("approximate_cost"), rs.getLong("sent_exceeds_original"),
                            rs.getLong("timestamp_out_of_range"), rs.getLong("pricing_tier_unmodeled")),
                    rs.getLong("lower_bound_events") > 0, nz(rs.getBigDecimal("lower_bound_spend")),
                    rs.getLong("lower_bound_events"));
        }).single();
    }

    public List<DayRow> byDay(long project, Instant from, Instant to) {
        return jdbc.sql(BY_DAY_SQL).params(params(project, from, to))
                .query((rs, n) -> new DayRow(rs.getObject("day", java.time.LocalDate.class), rs.getLong("events"),
                        nz(rs.getBigDecimal("spend")), rs.getLong("tokens_sent"), rs.getLong("tokens_output"),
                        nz(rs.getBigDecimal("dollars_saved")), rs.getLong("lower_bound_events")))
                .list();
    }

    public List<GroupRow> byModel(long project, Instant from, Instant to) {
        return groups(BY_MODEL_SQL, project, from, to);
    }

    public List<GroupRow> byUser(long project, Instant from, Instant to) {
        return groups(BY_USER_SQL, project, from, to);
    }

    public List<GroupRow> bySource(long project, Instant from, Instant to) {
        return groups(BY_SOURCE_SQL, project, from, to);
    }

    private List<GroupRow> groups(String sql, long project, Instant from, Instant to) {
        return jdbc.sql(sql).params(params(project, from, to)).query(ReportingRepository::group).list().stream()
                .sorted(Comparator.comparing(GroupRow::other)
                        .thenComparing(Comparator.comparing((GroupRow g) -> nz(g.spend())).reversed())
                        .thenComparing(Comparator.comparingLong(GroupRow::tokensSent).reversed())
                        .thenComparing(GroupRow::key))
                .toList();
    }

    private static GroupRow group(ResultSet rs, int n) throws SQLException {
        long sent = rs.getLong("tokens_sent"), cached = rs.getLong("tokens_cached");
        return new GroupRow(rs.getString("k"), rs.getBoolean("other"), rs.getLong("events"), nz(rs.getBigDecimal("spend")),
                sent, cached, rs.getLong("tokens_output"), ratio(cached, sent), rs.getLong("lower_bound_events"));
    }

    public List<SizeRow> largestRequests(long project, Instant from, Instant to) {
        return jdbc.sql(LARGEST_SQL).params(params(project, from, to))
                .query((rs, n) -> new SizeRow(rs.getString("provider"), rs.getString("model"), rs.getString("source"),
                        rs.getLong("requests"), rs.getLong("avg_sent"), rs.getLong("max_sent"), rs.getLong("avg_output")))
                .list();
    }

    /** Params for running these statements under EXPLAIN (used by the performance harness). */
    public static Map<String, Object> explainParams(long project, Instant from, Instant to) {
        return Map.of("project", project, "from", Timestamp.from(from), "to", Timestamp.from(to));
    }
}
