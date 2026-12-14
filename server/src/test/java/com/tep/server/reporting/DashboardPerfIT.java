package com.tep.server.reporting;

import static org.assertj.core.api.Assertions.assertThat;

import java.io.PrintWriter;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Instant;
import java.time.LocalDate;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;

import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfSystemProperty;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.jdbc.core.simple.JdbcClient;

import com.zaxxer.hikari.HikariDataSource;

import com.tep.server.IntegrationTestBase;

/**
 * Opt-in performance harness (not part of the default test run):
 *   mvn test -Dtest=DashboardPerfIT -Dtep.perf=true [-Dtep.perf.events=1000000]
 * Seeds synthetic events, runs EXPLAIN (ANALYZE, BUFFERS) on every dashboard query and times the whole dashboard.
 * The report is written to target/perf-report.txt.
 */
@EnabledIfSystemProperty(named = "tep.perf", matches = "true")
class DashboardPerfIT extends IntegrationTestBase {

    @Autowired JdbcClient client;
    @Autowired ReportingService service;
    @Autowired ReportingRepository repo;
    @Autowired javax.sql.DataSource dataSource;

    @Test
    void dashboardQueriesMeetTheOneSecondTargetOnLargeData() throws Exception {
        long events = Long.parseLong(System.getProperty("tep.perf.events", "1000000"));
        for (int i = 1; i <= 3; i++) jdbc.update("INSERT INTO projects (name) VALUES (?)", "perf-" + i);

        long t0 = System.nanoTime();
        String seed = new String(getClass().getResourceAsStream("/perf/seed-events.sql").readAllBytes())
                .replace("${EVENTS}", Long.toString(events));
        jdbc.execute(seed);
        jdbc.execute("VACUUM ANALYZE events");
        long seedMs = (System.nanoTime() - t0) / 1_000_000;

        Map<String, String> queries = new LinkedHashMap<>();
        queries.put("summary", ReportingRepository.SUMMARY_SQL);
        queries.put("by-day", ReportingRepository.BY_DAY_SQL);
        queries.put("by-model", ReportingRepository.BY_MODEL_SQL);
        queries.put("by-user", ReportingRepository.BY_USER_SQL);
        queries.put("by-source", ReportingRepository.BY_SOURCE_SQL);
        queries.put("largest", ReportingRepository.LARGEST_SQL);

        LocalDate today = LocalDate.now(ZoneOffset.UTC);
        Map<String, LocalDate[]> ranges = new LinkedHashMap<>();
        ranges.put("30 days (default)", new LocalDate[]{today.minusDays(29), today});
        ranges.put("366 days (max)", new LocalDate[]{today.minusDays(365), today});

        long default30Median = -1;
        StringBuilder out = new StringBuilder();
        out.append("rows=").append(jdbc.queryForObject("SELECT count(*) FROM events", Long.class))
                .append(" project1=").append(jdbc.queryForObject("SELECT count(*) FROM events WHERE project_id = 1", Long.class))
                .append(" project2=").append(jdbc.queryForObject("SELECT count(*) FROM events WHERE project_id = 2", Long.class))
                .append(" project3=").append(jdbc.queryForObject("SELECT count(*) FROM events WHERE project_id = 3", Long.class))
                .append(" seed+vacuum_ms=").append(seedMs)
                .append("\ntable=").append(jdbc.queryForObject("SELECT pg_size_pretty(pg_table_size('events'))", String.class))
                .append(" indexes=").append(jdbc.queryForObject("SELECT pg_size_pretty(pg_indexes_size('events'))", String.class)).append("\n");
        out.append(jdbc.queryForList("SELECT indexrelname || ' ' || pg_size_pretty(pg_relation_size(indexrelid)) FROM pg_stat_user_indexes WHERE relname = 'events'", String.class)).append("\n\n");

        for (var range : ranges.entrySet()) {
            Instant from = range.getValue()[0].atStartOfDay().toInstant(ZoneOffset.UTC);
            Instant to = range.getValue()[1].plusDays(1).atStartOfDay().toInstant(ZoneOffset.UTC);
            for (long project : new long[]{1, 3}) {
                out.append("==== project ").append(project).append(", ").append(range.getKey()).append(" ====\n");
                var params = ReportingRepository.explainParams(project, from, to);
                for (var q : queries.entrySet()) {
                    client.sql("EXPLAIN (ANALYZE, BUFFERS) " + q.getValue()).params(params).query(String.class).list(); // warm cache
                    List<String> plan = client.sql("EXPLAIN (ANALYZE, BUFFERS) " + q.getValue()).params(params).query(String.class).list();
                    out.append("-- ").append(q.getKey()).append("\n");
                    plan.forEach(l -> out.append("   ").append(l).append("\n"));
                }
                ReportingService.Range r = new ReportingService.Range(range.getValue()[0], range.getValue()[1]);
                reportingService.clearCache();
                service.dashboard(project, r); // warm up the database cache (not the result cache)
                List<Long> times = new ArrayList<>();
                for (int i = 0; i < 7; i++) {
                    reportingService.clearCache(); // cold: measure the queries, never the result cache
                    long s = System.nanoTime();
                    service.dashboard(project, r);
                    times.add((System.nanoTime() - s) / 1_000_000);
                }
                Collections.sort(times);
                if (project == 1 && range.getKey().startsWith("30 days")) default30Median = times.get(times.size() / 2);
                List<Long> serial = new ArrayList<>();
                for (int i = 0; i < 5; i++) {
                    long s = System.nanoTime();
                    service.summary(project, r);
                    service.byDay(project, r);
                    service.byModel(project, r);
                    service.byUser(project, r);
                    service.bySource(project, r);
                    service.largestRequests(project, r);
                    serial.add((System.nanoTime() - s) / 1_000_000);
                }
                Collections.sort(serial);
                out.append(">>> DASHBOARD project ").append(project).append(" ").append(range.getKey())
                        .append(": parallel median=").append(times.get(times.size() / 2)).append("ms max=").append(times.get(times.size() - 1))
                        .append("ms; serial median=").append(serial.get(serial.size() / 2)).append("ms\n\n");
            }
        }
        out.append(concurrentLoads(today));
        Files.createDirectories(Path.of("target"));
        try (PrintWriter w = new PrintWriter(Files.newBufferedWriter(Path.of("target/perf-report.txt")))) {
            w.print(out);
        }
        System.out.println(out);
        assertThat(out.toString()).contains(">>> DASHBOARD");
        // The gate: the default 30-day page on the 1M-event dataset must load in under 1 second (median of 7 cold runs).
        assertThat(default30Median).as("default 30-day dashboard median (ms) on the large dataset").isBetween(0L, 999L);
    }

    /**
     * 20 simultaneous dashboard loads for the biggest project, with the result cache cleared first:
     * (a) all 20 ask for the same range (single flight: one computation shared), (b) 20 distinct 30-day ranges, so every
     * load misses the cache and runs its own six queries on a pool of limited size. Reports p50/p95/max and the peak
     * number of threads waiting for a connection. Starvation would show up as errors or connection-acquire timeouts.
     */
    private String concurrentLoads(LocalDate today) throws Exception {
        StringBuilder out = new StringBuilder("==== 20 concurrent dashboard loads, project 1 (3 computation slots, 10s queue wait) ====\n");
        int poolSize = ((HikariDataSource) dataSource).getMaximumPoolSize();
        out.append("hikari maximum-pool-size=").append(poolSize).append("\n");
        for (String scenario : List.of("same range (single flight)", "20 distinct ranges (all cache misses)")) {
            reportingService.clearCache();
            ExecutorService pool = Executors.newFixedThreadPool(20);
            CountDownLatch go = new CountDownLatch(1);
            List<Future<Long>> futures = new ArrayList<>();
            for (int i = 0; i < 20; i++) {
                int shift = scenario.startsWith("same") ? 0 : i;
                futures.add(pool.submit(() -> {
                    go.await();
                    LocalDate to = today.minusDays(shift);
                    long t = System.nanoTime();
                    service.dashboard(1, new ReportingService.Range(to.minusDays(29), to));
                    return (System.nanoTime() - t) / 1_000_000;
                }));
            }
            int[] peakWaiting = {0};
            Thread sampler = new Thread(() -> {
                var mx = ((HikariDataSource) dataSource).getHikariPoolMXBean();
                while (!Thread.currentThread().isInterrupted()) {
                    peakWaiting[0] = Math.max(peakWaiting[0], mx.getThreadsAwaitingConnection());
                    try { Thread.sleep(10); } catch (InterruptedException e) { return; }
                }
            });
            sampler.start();
            long wall = System.nanoTime();
            go.countDown();
            List<Long> latencies = new ArrayList<>();
            int errors = 0, busy = 0;
            for (Future<Long> f : futures) {
                try {
                    latencies.add(f.get(120, java.util.concurrent.TimeUnit.SECONDS));
                } catch (java.util.concurrent.ExecutionException e) {
                    if (e.getCause() instanceof ReportingService.BusyException) busy++; else errors++;
                } catch (Exception e) {
                    errors++;
                }
            }
            long wallMs = (System.nanoTime() - wall) / 1_000_000;
            sampler.interrupt();
            pool.shutdownNow();
            Collections.sort(latencies);
            if (latencies.isEmpty()) latencies.add(-1L);
            out.append(">>> ").append(scenario).append(": ok=").append(latencies.size()).append(" http503_busy=").append(busy)
                    .append(" errors=").append(errors).append(" p50=").append(latencies.get(latencies.size() / 2)).append("ms p95=")
                    .append(latencies.get((int) Math.ceil(latencies.size() * 0.95) - 1)).append("ms max=")
                    .append(latencies.get(latencies.size() - 1)).append("ms wall=").append(wallMs)
                    .append("ms peak_threads_awaiting_connection=").append(peakWaiting[0]).append("\n");
            assertThat(errors).as("no failed loads (pool starvation, query timeouts) in: " + scenario).isZero();
        }
        return out.append("\n").toString();
    }
}
