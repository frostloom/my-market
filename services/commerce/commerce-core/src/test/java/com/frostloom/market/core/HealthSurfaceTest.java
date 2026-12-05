package com.frostloom.market.core;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.web.client.TestRestTemplate;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;

/**
 * The health surface every deployable must expose.
 *
 * <p>Liveness answers "is this process wedged?" and must not depend on
 * infrastructure — a liveness probe that goes red when the database blips gets
 * the pod restarted for someone else's outage. Readiness answers "can this
 * process serve?" and must be red until its infrastructure is configured, which
 * is why it is DOWN here: the test starts the service with no database and no
 * broker.
 *
 * <p>{@code management.prometheus.metrics.export.enabled=true} restores the
 * production default. The Spring Boot test harness switches metric export off
 * for tests, so without this property the scrape endpoint is absent in exactly
 * the environment that is supposed to prove it exists.
 */
@SpringBootTest(
        webEnvironment = SpringBootTest.WebEnvironment.RANDOM_PORT,
        properties = "management.prometheus.metrics.export.enabled=true")
class HealthSurfaceTest {

    @Autowired
    private TestRestTemplate http;

    @Test
    void livenessIsUp() {
        ResponseEntity<String> response = http.getForEntity("/health/liveness", String.class);

        assertEquals(HttpStatus.OK, response.getStatusCode());
        assertTrue(response.getBody().contains("\"status\":\"UP\""), response.getBody());
    }

    @Test
    void readinessFailsClosedWithoutInfrastructureConfig() {
        ResponseEntity<String> response = http.getForEntity("/health/readiness", String.class);

        assertEquals(HttpStatus.SERVICE_UNAVAILABLE, response.getStatusCode());
        assertTrue(response.getBody().contains("\"status\":\"DOWN\""), response.getBody());
    }

    @Test
    void metricsAreExposed() {
        ResponseEntity<String> response = http.getForEntity("/metrics", String.class);

        assertEquals(HttpStatus.OK, response.getStatusCode());
        assertTrue(response.getBody().contains("jvm_memory_used_bytes"), "Prometheus scrape is not wired");
    }
}
