package com.frostloom.market.health;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.Test;
import org.springframework.boot.actuate.health.Health;
import org.springframework.boot.actuate.health.Status;

/**
 * Readiness must fail closed when the infrastructure a service needs is not
 * configured.
 *
 * <p>A readiness probe that reports UP before the service can reach its
 * database and broker is worse than no probe: Kubernetes starts sending
 * traffic to a process that will fail every request. This indicator therefore
 * reports DOWN for a missing required key, and the service's readiness group
 * includes it.
 *
 * <p>The indicator never echoes a configured value — only the names of the keys
 * that are missing. A health endpoint is commonly reachable by anyone who can
 * reach the pod.
 */
class RequiredConfigHealthIndicatorTest {

    private static final List<String> KEYS =
            List.of("spring.datasource.url", "rocketmq.name-server");

    private static RequiredConfigHealthIndicator indicator(Map<String, String> config) {
        return new RequiredConfigHealthIndicator(KEYS, config::get);
    }

    @Test
    void reportsDownWhenARequiredKeyIsMissing() {
        Health health = indicator(Map.of("spring.datasource.url", "jdbc:mysql://db:3306/commerce"))
                .health();

        assertEquals(Status.DOWN, health.getStatus());
        assertEquals(List.of("rocketmq.name-server"), health.getDetails().get("missing"));
    }

    @Test
    void reportsDownWhenARequiredKeyIsBlank() {
        Health health = indicator(Map.of(
                        "spring.datasource.url", "   ",
                        "rocketmq.name-server", "broker:9876"))
                .health();

        assertEquals(Status.DOWN, health.getStatus());
        assertEquals(List.of("spring.datasource.url"), health.getDetails().get("missing"));
    }

    @Test
    void reportsUpWhenEveryRequiredKeyIsPresent() {
        Health health = indicator(Map.of(
                        "spring.datasource.url", "jdbc:mysql://db:3306/commerce",
                        "rocketmq.name-server", "broker:9876"))
                .health();

        assertEquals(Status.UP, health.getStatus());
        assertFalse(health.getDetails().containsKey("missing"));
    }

    @Test
    void neverEchoesAConfiguredValue() {
        Health health = indicator(Map.of(
                        "spring.datasource.url", "jdbc:mysql://db:3306/commerce?password=hunter2",
                        "rocketmq.name-server", ""))
                .health();

        String rendered = health.getDetails().toString();
        assertTrue(rendered.contains("rocketmq.name-server"), "the missing key name must be reported");
        assertFalse(rendered.contains("hunter2"), "a configured value leaked into the health details");
    }
}
