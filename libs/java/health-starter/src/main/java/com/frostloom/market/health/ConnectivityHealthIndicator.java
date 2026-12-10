package com.frostloom.market.health;

import java.sql.Connection;
import java.sql.SQLException;
import java.time.Duration;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.ThreadFactory;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;
import java.util.concurrent.atomic.AtomicBoolean;
import javax.sql.DataSource;
import org.springframework.boot.actuate.health.Health;
import org.springframework.boot.actuate.health.HealthIndicator;

/**
 * Reports DOWN when the configured database does not answer.
 *
 * <p>Readiness has two questions and they fail differently. Configuration
 * presence ({@link RequiredConfigHealthIndicator}) answers "does this service
 * know where its database is"; this one answers "is it there". Without the
 * second, a service keeps advertising itself as ready while every request fails:
 * stopping MySQL under the running trade service returned 500 for every call
 * while {@code /health/readiness} still answered 200 UP.
 *
 * <p>Liveness stays out of this. It must never dial infrastructure, or a
 * database outage restarts every pod and turns one incident into two. Only
 * readiness asks this question.
 *
 * <p>The probe has to answer even when the connect attempt does not: a dropped
 * route or a firewalled port leaves the driver waiting far longer than a probe
 * budget, so the check runs on its own single daemon thread under a timeout. If
 * an attempt is still outstanding when the next probe is due, that is itself
 * the answer — the database is not answering in time — and no second attempt is
 * started, so a blackholed host cannot accumulate threads.
 *
 * <p>Results are cached briefly because the endpoint needs no token: a client
 * that hammers it must not open a connection per request.
 *
 * <p>Details are fixed reason words, never the driver's exception text: that
 * text can carry the JDBC URL, and a health endpoint is reachable by anyone who
 * can reach the pod.
 */
public final class ConnectivityHealthIndicator implements HealthIndicator {

    /** How long a probe result stands before the next readiness call re-probes. */
    private static final Duration DEFAULT_CACHE = Duration.ofSeconds(1);

    /** How long a probe may take before it is reported as a timeout. */
    private static final Duration DEFAULT_TIMEOUT = Duration.ofSeconds(2);

    private static final int VALIDATION_SECONDS = 1;

    private final DataSource dataSource;
    private final Duration timeout;
    private final long cacheNanos;
    private final ExecutorService probes;
    private final AtomicBoolean inFlight = new AtomicBoolean();

    private volatile Health cached;
    private volatile long cachedAtNanos;

    public ConnectivityHealthIndicator(DataSource dataSource) {
        this(dataSource, DEFAULT_TIMEOUT);
    }

    public ConnectivityHealthIndicator(DataSource dataSource, Duration timeout) {
        this(dataSource, timeout, DEFAULT_CACHE);
    }

    ConnectivityHealthIndicator(DataSource dataSource, Duration timeout, Duration cache) {
        this.dataSource = dataSource;
        this.timeout = timeout;
        this.cacheNanos = cache.toNanos();
        ThreadFactory daemon = runnable -> {
            Thread thread = new Thread(runnable, "readiness-probe");
            thread.setDaemon(true);
            return thread;
        };
        this.probes = Executors.newSingleThreadExecutor(daemon);
    }

    @Override
    public synchronized Health health() {
        long now = System.nanoTime();
        if (cached != null && now - cachedAtNanos < cacheNanos) {
            return cached;
        }

        Health fresh = probe();
        cached = fresh;
        cachedAtNanos = System.nanoTime();
        return fresh;
    }

    private Health probe() {
        if (!inFlight.compareAndSet(false, true)) {
            // The previous attempt has not returned within the budget. Starting
            // another would only stack blocked connections on a database that is
            // already not answering.
            return down("timeout");
        }

        Future<Health> attempt = probes.submit(() -> {
            try {
                return attempt();
            } finally {
                inFlight.set(false);
            }
        });
        try {
            return attempt.get(timeout.toMillis(), TimeUnit.MILLISECONDS);
        } catch (TimeoutException e) {
            // Leave the attempt running: it clears inFlight when it returns, and
            // the next probe after that gets a fresh connection.
            return down("timeout");
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            return down("interrupted");
        } catch (Exception e) {
            return down("unreachable");
        }
    }

    private Health attempt() {
        try (Connection connection = dataSource.getConnection()) {
            if (!connection.isValid(VALIDATION_SECONDS)) {
                return down("invalid");
            }
            return Health.up().withDetail("datasource", "reachable").build();
        } catch (SQLException e) {
            // A refused port, bad credentials, or a pool handing back a dead
            // connection: each means the service cannot serve right now.
            return down("unreachable");
        }
    }

    private static Health down(String reason) {
        return Health.down().withDetail("datasource", reason).build();
    }
}
