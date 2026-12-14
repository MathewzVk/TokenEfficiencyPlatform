package com.tep.server.reporting;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.mockito.ArgumentMatchers.anyLong;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.when;

import java.time.Clock;
import java.time.Duration;
import java.time.LocalDate;
import java.time.ZoneOffset;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;

import org.junit.jupiter.api.Test;

import com.tep.server.reporting.ReportingService.BusyException;
import com.tep.server.reporting.ReportingService.Range;
import com.tep.server.reporting.Reports.Quality;
import com.tep.server.reporting.Reports.Summary;

class ReportingServiceBusyTest {

    private static Summary emptySummary(LocalDate from, LocalDate to) {
        return new Summary(from, to, 0, java.math.BigDecimal.ZERO, 0, 0, 0, null, 0, java.math.BigDecimal.ZERO, 0,
                new Quality(0, 0, 0, 0, 0, 0, 0), false, java.math.BigDecimal.ZERO, 0);
    }

    private static Range range(int shift) {
        LocalDate to = LocalDate.of(2025, 3, 10).minusDays(shift);
        return new Range(to.minusDays(29), to);
    }

    /** A repository whose summary query blocks until released, so computations hold their slots. */
    private ReportingRepository blockingRepo(CountDownLatch release, CountDownLatch started) {
        ReportingRepository repo = mock(ReportingRepository.class);
        when(repo.summary(anyLong(), any(), any(), any(), any())).thenAnswer(inv -> {
            started.countDown();
            release.await(20, TimeUnit.SECONDS);
            return emptySummary(inv.getArgument(3), inv.getArgument(4));
        });
        when(repo.byDay(anyLong(), any(), any())).thenReturn(List.of());
        when(repo.byModel(anyLong(), any(), any())).thenReturn(List.of());
        when(repo.byUser(anyLong(), any(), any())).thenReturn(List.of());
        when(repo.bySource(anyLong(), any(), any())).thenReturn(List.of());
        when(repo.largestRequests(anyLong(), any(), any())).thenReturn(List.of());
        return repo;
    }

    @Test
    void extraComputationsQueueThenGetBusyAfterTheWaitAndSucceedOnceSlotsFree() throws Exception {
        CountDownLatch release = new CountDownLatch(1), started = new CountDownLatch(2);
        ReportingService service = new ReportingService(blockingRepo(release, started), Clock.systemUTC(),
                Duration.ZERO /* no result cache: every call computes */, 10, 2 /* slots */, Duration.ofMillis(300));
        ExecutorService pool = Executors.newFixedThreadPool(4);
        try {
            Future<?> a = pool.submit(() -> service.dashboard(1, range(0)));
            Future<?> b = pool.submit(() -> service.dashboard(1, range(1)));
            assertThat(started.await(5, TimeUnit.SECONDS)).as("both slots are held").isTrue();

            // a third computation cannot get a slot within 300 ms: 503 instead of more database load
            long t = System.nanoTime();
            assertThatThrownBy(() -> service.dashboard(1, range(2))).isInstanceOf(BusyException.class);
            assertThat((System.nanoTime() - t) / 1_000_000).isBetween(250L, 5_000L);

            release.countDown();
            a.get(10, TimeUnit.SECONDS);
            b.get(10, TimeUnit.SECONDS);
            // slots were released: a new computation works again
            assertThat(service.dashboard(1, range(3))).isNotNull();
        } finally {
            release.countDown();
            pool.shutdownNow();
        }
    }

    @Test
    void waitersWithinTheQueueTimeoutAreServedWhenASlotFrees() throws Exception {
        CountDownLatch release = new CountDownLatch(1), started = new CountDownLatch(1);
        ReportingService service = new ReportingService(blockingRepo(release, started), Clock.systemUTC(), Duration.ZERO, 10, 1,
                Duration.ofSeconds(10));
        ExecutorService pool = Executors.newFixedThreadPool(2);
        try {
            Future<?> first = pool.submit(() -> service.dashboard(1, range(0)));
            assertThat(started.await(5, TimeUnit.SECONDS)).isTrue();
            Future<?> queued = pool.submit(() -> service.dashboard(1, range(1)));
            Thread.sleep(200);
            assertThat(queued.isDone()).as("still queued, not failed").isFalse();
            release.countDown();
            first.get(10, TimeUnit.SECONDS);
            queued.get(10, TimeUnit.SECONDS);
        } finally {
            release.countDown();
            pool.shutdownNow();
        }
    }

    @Test
    void identicalConcurrentLoadsShareOneSlotAndOneComputation() throws Exception {
        CountDownLatch release = new CountDownLatch(1), started = new CountDownLatch(1);
        ReportingRepository repo = blockingRepo(release, started);
        ReportingService service = new ReportingService(repo, Clock.systemUTC(), Duration.ofSeconds(30), 10, 1, Duration.ofMillis(200));
        ExecutorService pool = Executors.newFixedThreadPool(6);
        try {
            List<Future<?>> all = new java.util.ArrayList<>();
            for (int i = 0; i < 6; i++) all.add(pool.submit(() -> service.dashboard(1, range(0))));
            assertThat(started.await(5, TimeUnit.SECONDS)).isTrue();
            Thread.sleep(400); // longer than the queue timeout: waiters on the same key must not need a slot
            release.countDown();
            for (Future<?> f : all) f.get(10, TimeUnit.SECONDS); // none of them fails with BusyException
            org.mockito.Mockito.verify(repo, org.mockito.Mockito.times(1)).summary(anyLong(), any(), any(), any(), any());
        } finally {
            release.countDown();
            pool.shutdownNow();
        }
    }

    @Test
    void rangeHelperStillDefaultsToThirtyDays() {
        ReportingService service = new ReportingService(mock(ReportingRepository.class),
                Clock.fixed(java.time.Instant.parse("2025-03-10T12:00:00Z"), ZoneOffset.UTC), Duration.ofSeconds(30), 10, 3, Duration.ofSeconds(10));
        Range r = service.range(null, null);
        assertThat(r.to()).isEqualTo(LocalDate.of(2025, 3, 10));
        assertThat(r.from()).isEqualTo(LocalDate.of(2025, 2, 9));
    }
}
