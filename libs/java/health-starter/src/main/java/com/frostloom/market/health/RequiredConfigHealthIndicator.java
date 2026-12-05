package com.frostloom.market.health;

import java.util.List;
import java.util.function.Function;
import org.springframework.boot.actuate.health.Health;
import org.springframework.boot.actuate.health.HealthIndicator;

/**
 * Reports DOWN when a required configuration key is absent or blank.
 *
 * <p>Readiness has to fail closed. A service that reports UP before it knows
 * where its database or broker is will receive traffic it cannot serve, and
 * Kubernetes will keep sending it. The check is on configuration presence, not
 * on connectivity: a liveness probe that dials infrastructure turns someone
 * else's outage into a restart loop.
 *
 * <p>Only the names of the missing keys are reported. Health endpoints are
 * reachable from inside the cluster and often from outside it; a value echoed
 * back here is a value leaked.
 */
public final class RequiredConfigHealthIndicator implements HealthIndicator {

    private final List<String> requiredKeys;
    private final Function<String, String> config;

    public RequiredConfigHealthIndicator(List<String> requiredKeys, Function<String, String> config) {
        this.requiredKeys = List.copyOf(requiredKeys);
        this.config = config;
    }

    @Override
    public Health health() {
        List<String> missing = requiredKeys.stream()
                .filter(key -> {
                    String value = config.apply(key);
                    return value == null || value.isBlank();
                })
                .toList();

        if (!missing.isEmpty()) {
            return Health.down().withDetail("missing", missing).build();
        }
        return Health.up().build();
    }
}
