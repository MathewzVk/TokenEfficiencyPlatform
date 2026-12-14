package com.tep.server.dashboard;

import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayDeque;
import java.util.Deque;
import java.util.HashMap;
import java.util.Map;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.stereotype.Component;

/** Sliding-window limiter for failed sign-ins, keyed by the client's remote address (X-Forwarded-For is not trusted). */
@Component
public class LoginRateLimiter {

    private static final int MAX_TRACKED = 10_000;

    private final Clock clock;
    private final int maxFailures;
    private final Duration window;
    private final Map<String, Deque<Instant>> failures = new HashMap<>();

    public LoginRateLimiter(Clock clock, @Value("${tep.dashboard.signin-max-failures:5}") int maxFailures,
                            @Value("${tep.dashboard.signin-window:15m}") Duration window) {
        this.clock = clock;
        this.maxFailures = maxFailures;
        this.window = window;
    }

    public synchronized boolean blocked(String client) {
        Deque<Instant> q = failures.get(client);
        if (q == null) return false;
        prune(q);
        if (q.isEmpty()) {
            failures.remove(client);
            return false;
        }
        return q.size() >= maxFailures;
    }

    public synchronized void recordFailure(String client) {
        if (failures.size() >= MAX_TRACKED && !failures.containsKey(client)) {
            failures.values().removeIf(q -> {
                prune(q);
                return q.isEmpty();
            });
            if (failures.size() >= MAX_TRACKED) return;
        }
        failures.computeIfAbsent(client, k -> new ArrayDeque<>()).addLast(clock.instant());
    }

    /** Forgets all recorded failures (used by tests). */
    public synchronized void clear() {
        failures.clear();
    }

    private void prune(Deque<Instant> q) {
        Instant cutoff = clock.instant().minus(window);
        while (!q.isEmpty() && q.peekFirst().isBefore(cutoff)) q.pollFirst();
    }
}
