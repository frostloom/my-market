package com.frostloom.market.health;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.function.Function;
import javax.sql.DataSource;
import org.junit.jupiter.api.Test;
import org.springframework.boot.actuate.health.Health;
import org.springframework.boot.actuate.health.Status;

/**
 * Readiness must reflect whether the dependencies actually answer, not only
 * whether their addresses are configured.
 *
 * <p>Found by stopping MySQL under the running trade service: every business
 * request returned 500 while {@code /health/readiness} still answered
 * {@code 200 {"status":"UP"}} and the container stayed healthy. The existing
 * indicator checks configuration presence, so a service that knows where its
 * database is but cannot reach it keeps advertising itself as ready.
 *
 * <p>Liveness must not change: it still never dials infrastructure, or a
 * database outage would restart every pod and turn one incident into two.
 */
class ConnectivityReadinessTest {

    private static final List<String> KEYS = List.of("spring.datasource.url");
    private static final Function<String, String> CONFIG =
            key -> "spring.datasource.url".equals(key) ? "jdbc:mysql://db:3306/commerce" : null;

    @Test
    void readinessIsDownWhenTheDatasourceRefuses() {
        Health health = new ConnectivityHealthIndicator(TestDataSources.unreachable()).health();

        assertEquals(Status.DOWN, health.getStatus());
        assertEquals("unreachable", health.getDetails().get("datasource"));
    }

    @Test
    void readinessIsDownWhenTheConnectionIsNotUsable() {
        // The harder case: the port answers, so a probe that only checked "did
        // getConnection throw" would call this healthy.
        Health health = new ConnectivityHealthIndicator(TestDataSources.invalid()).health();

        assertEquals(Status.DOWN, health.getStatus());
        assertEquals("invalid", health.getDetails().get("datasource"));
    }

    @Test
    void readinessIsUpWhenTheDatasourceAnswers() {
        assertEquals(Status.UP,
                new ConnectivityHealthIndicator(TestDataSources.reachable()).health().getStatus());
    }

    @Test
    void readinessNamesNoCredentialInItsDetail() {
        // The detail is a fixed reason word, never the driver's message: that
        // message can carry the JDBC URL, and anyone who can reach the pod can
        // read this endpoint.
        Health health = new ConnectivityHealthIndicator(TestDataSources.unreachable()).health();
        String rendered = health.getDetails().toString();
        assertTrue(rendered.length() < 200, "detail is too long to be a reason: " + rendered);
        assertFalse(rendered.contains("@") || rendered.contains("password"),
                "detail leaks a connection string: " + rendered);
    }

    @Test
    void aReadinessFailureMakesTheProbeAnswer503() {
        HealthController controller = new HealthController(
                KEYS, CONFIG, Optional.of(new ConnectivityHealthIndicator(TestDataSources.unreachable())));

        assertEquals(503, controller.readiness().getStatusCode().value());
    }

    @Test
    void livenessStaysUpWhileTheDatasourceIsDown() {
        // The point of the split: an unreachable database must stop traffic, not
        // restart the process. Kubernetes restarts on liveness, and a restart
        // loop during someone else's outage makes the incident worse.
        HealthController controller = new HealthController(
                KEYS, CONFIG, Optional.of(new ConnectivityHealthIndicator(TestDataSources.unreachable())));

        assertEquals(Map.of("status", "UP"), controller.liveness());
    }

    @Test
    void aServiceWithNoDatasourceConfiguredHasNoConnectivityCheck() {
        // A service that has no datasource bean must not silently acquire a
        // probe that dials one: core builds its own sources inside its
        // repositories and has none in the context.
        HealthController controller = new HealthController(List.of(), key -> null, Optional.empty());

        assertEquals(200, controller.readiness().getStatusCode().value());
    }

    @Test
    void aDatasourceThatHangsIsDownWithinTheTimeout() {
        // A dropped route does not refuse: the connect attempt sits there. The
        // probe has to answer anyway, or readiness hangs exactly when it matters.
        CountDownLatch release = new CountDownLatch(1);
        DataSource hanging = TestDataSources.hanging(release, new AtomicInteger());
        try {
            ConnectivityHealthIndicator indicator =
                    new ConnectivityHealthIndicator(hanging, Duration.ofMillis(200));

            long started = System.nanoTime();
            Health health = indicator.health();
            long elapsedMs = (System.nanoTime() - started) / 1_000_000;

            assertEquals(Status.DOWN, health.getStatus());
            assertEquals("timeout", health.getDetails().get("datasource"));
            assertTrue(elapsedMs < 2_000, "the probe took " + elapsedMs + " ms");
        } finally {
            release.countDown();
        }
    }

    @Test
    void repeatedProbesWithinTheCacheWindowDoNotOpenAnotherConnection() {
        // The readiness endpoint is reachable without a token, so a client that
        // hammers it must not be able to open a connection per request.
        AtomicInteger opened = new AtomicInteger();
        ConnectivityHealthIndicator indicator =
                new ConnectivityHealthIndicator(TestDataSources.counting(opened));

        indicator.health();
        indicator.health();
        indicator.health();

        assertEquals(1, opened.get());
    }

    @Test
    void aHangingAttemptIsNotRestackedOnTheNextProbe() throws Exception {
        // A blackholed host would otherwise queue one blocked connection per
        // readiness scrape: the answers are already known, and every queued
        // attempt is another connection the driver opens once the host returns.
        CountDownLatch release = new CountDownLatch(1);
        AtomicInteger opened = new AtomicInteger();
        ConnectivityHealthIndicator indicator = new ConnectivityHealthIndicator(
                TestDataSources.hanging(release, opened), Duration.ofMillis(50), Duration.ZERO);

        assertEquals(Status.DOWN, indicator.health().getStatus());
        assertEquals(Status.DOWN, indicator.health().getStatus());
        assertEquals(Status.DOWN, indicator.health().getStatus());

        // Let the outstanding attempt finish, then give anything queued behind
        // it time to drain: a stacked attempt is invisible until it runs.
        release.countDown();
        Thread.sleep(1_000);

        assertEquals(1, opened.get(), "a hanging attempt was restacked");
    }
}
