package com.tep.server.reporting;

import java.time.Clock;
import java.time.Instant;
import java.time.LocalDate;
import java.time.ZoneOffset;
import java.time.temporal.ChronoUnit;
import java.time.Duration;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.CompletionException;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Semaphore;
import java.util.concurrent.TimeUnit;

import com.tep.server.reporting.Reports.Dashboard;
import com.tep.server.reporting.Reports.DayRow;
import com.tep.server.reporting.Reports.GroupRow;
import com.tep.server.reporting.Reports.SizeRow;
import com.tep.server.reporting.Reports.Summary;

import jakarta.annotation.PreDestroy;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.stereotype.Service;

/** Validates the UTC date range (default last 30 days, max 366) and runs the dashboard queries concurrently. */
@Service
public class ReportingService {

    public static final int MAX_DAYS = 366;
    public static final int DEFAULT_DAYS = 30;

    public static class InvalidRangeException extends RuntimeException {
        public InvalidRangeException(String message) {
            super(message);
        }
    }

    /** Thrown when too many dashboards are being computed and the wait for a slot ran out. Mapped to HTTP 503. */
    public static class BusyException extends RuntimeException {
        public BusyException() {
            super("The dashboard is busy. Please retry in a few seconds.");
        }
    }

    public record Range(LocalDate from, LocalDate to) {
        Instant start() {
            return from.atStartOfDay().toInstant(ZoneOffset.UTC);
        }

        Instant endExclusive() {
            return to.plusDays(1).atStartOfDay().toInstant(ZoneOffset.UTC);
        }
    }

    private final ReportingRepository repo;
    private final Clock clock;
    private final ExecutorService pool = Executors.newVirtualThreadPerTaskExecutor();

    private record Key(long project, LocalDate from, LocalDate to) {
    }

    private record Entry(CompletableFuture<Dashboard> result, Instant expires) {
    }

    private final Duration cacheTtl;
    /** Bounds how many dashboard computations (six queries each) run at once; extra requests queue for a slot. */
    private final Semaphore slots;
    private final Duration queueTimeout;
    /** LRU of dashboard results keyed by (project, date range), bounded by cache-max-entries. Guarded by itself. */
    private final Map<Key, Entry> cache;

    public ReportingService(ReportingRepository repo, Clock clock,
                            @Value("${tep.dashboard.cache-ttl:30s}") Duration cacheTtl,
                            @Value("${tep.dashboard.cache-max-entries:200}") int cacheMaxEntries,
                            @Value("${tep.dashboard.max-concurrent-computations:3}") int maxConcurrent,
                            @Value("${tep.dashboard.queue-timeout:10s}") Duration queueTimeout) {
        this.slots = new Semaphore(Math.max(1, maxConcurrent), true);
        this.queueTimeout = queueTimeout;
        this.repo = repo;
        this.clock = clock;
        this.cacheTtl = cacheTtl;
        this.cache = new LinkedHashMap<>(16, 0.75f, true) {
            @Override
            protected boolean removeEldestEntry(Map.Entry<Key, Entry> eldest) {
                return size() > cacheMaxEntries;
            }
        };
    }

    /** Drops all cached dashboards (used by tests and after data changes that must show immediately). */
    public void clearCache() {
        synchronized (cache) {
            cache.clear();
        }
    }

    @PreDestroy
    void shutdown() {
        pool.shutdown();
    }

    public Range range(LocalDate from, LocalDate to) {
        LocalDate today = LocalDate.now(clock.withZone(ZoneOffset.UTC));
        LocalDate end = to != null ? to : today;
        LocalDate start = from != null ? from : end.minusDays(DEFAULT_DAYS - 1);
        if (start.isAfter(end)) {
            throw new InvalidRangeException("'from' must not be after 'to'");
        }
        if (ChronoUnit.DAYS.between(start, end) + 1 > MAX_DAYS) {
            throw new InvalidRangeException("date range is limited to " + MAX_DAYS + " days");
        }
        return new Range(start, end);
    }

    public Summary summary(long project, Range r) {
        return repo.summary(project, r.start(), r.endExclusive(), r.from(), r.to());
    }

    public List<DayRow> byDay(long project, Range r) {
        return repo.byDay(project, r.start(), r.endExclusive());
    }

    public List<GroupRow> byModel(long project, Range r) {
        return repo.byModel(project, r.start(), r.endExclusive());
    }

    public List<GroupRow> byUser(long project, Range r) {
        return repo.byUser(project, r.start(), r.endExclusive());
    }

    public List<GroupRow> bySource(long project, Range r) {
        return repo.bySource(project, r.start(), r.endExclusive());
    }

    public List<SizeRow> largestRequests(long project, Range r) {
        return repo.largestRequests(project, r.start(), r.endExclusive());
    }

    /**
     * The dashboard for one project and range, from a short-lived cache. Concurrent loads of the same (project, range)
     * share one computation (single flight), so a burst of page loads costs one set of queries, not one per viewer.
     * Data can be up to cache-ttl (default 30s) old. Failed loads are not cached.
     */
    public Dashboard dashboard(long project, Range r) {
        if (cacheTtl.isZero() || cacheTtl.isNegative()) {
            return loadLimited(project, r);
        }
        Key key = new Key(project, r.from(), r.to());
        CompletableFuture<Dashboard> result;
        boolean owner = false;
        synchronized (cache) {
            Instant now = clock.instant();
            Entry e = cache.get(key);
            if (e == null || !now.isBefore(e.expires())) {
                result = new CompletableFuture<>();
                cache.put(key, new Entry(result, now.plus(cacheTtl)));
                owner = true;
            } else {
                result = e.result();
            }
        }
        if (owner) {
            try {
                result.complete(loadLimited(project, r));
            } catch (Throwable t) {
                synchronized (cache) {
                    cache.remove(key);
                }
                result.completeExceptionally(t);
            }
        }
        try {
            return result.join();
        } catch (CompletionException ex) {
            throw ex.getCause() instanceof RuntimeException re ? re : ex;
        }
    }

    /**
     * Waits for one of the computation slots (default 3 at a time, extra requests queue fair-first-in-first-out). If no
     * slot frees up within queue-timeout (default 10s) the request fails fast with {@link BusyException} instead of
     * piling more load onto the database.
     */
    private Dashboard loadLimited(long project, Range r) {
        boolean acquired;
        try {
            acquired = slots.tryAcquire(queueTimeout.toMillis(), TimeUnit.MILLISECONDS);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            throw new BusyException();
        }
        if (!acquired) {
            throw new BusyException();
        }
        try {
            return load(project, r);
        } finally {
            slots.release();
        }
    }

    /**
     * Runs the six aggregate queries concurrently on virtual threads. They are independent scans of the same range, so
     * wall time is about the slowest query instead of the sum. Measured on 1M events (DashboardPerfIT, 700K-event
     * project, 366-day range): 618 ms concurrent vs 2176 ms sequential, against a 1 s target. Do not serialize them.
     * Concurrency is bounded by the Hikari pool (TEP_DB_POOL_SIZE); extra queries queue for a connection.
     */
    private Dashboard load(long project, Range r) {
        Instant s = r.start(), e = r.endExclusive();
        var summary = CompletableFuture.supplyAsync(() -> repo.summary(project, s, e, r.from(), r.to()), pool);
        var day = CompletableFuture.supplyAsync(() -> repo.byDay(project, s, e), pool);
        var model = CompletableFuture.supplyAsync(() -> repo.byModel(project, s, e), pool);
        var user = CompletableFuture.supplyAsync(() -> repo.byUser(project, s, e), pool);
        var source = CompletableFuture.supplyAsync(() -> repo.bySource(project, s, e), pool);
        var largest = CompletableFuture.supplyAsync(() -> repo.largestRequests(project, s, e), pool);
        return new Dashboard(summary.join(), day.join(), model.join(), user.join(), source.join(), largest.join());
    }
}
