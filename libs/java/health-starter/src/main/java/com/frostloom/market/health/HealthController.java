package com.frostloom.market.health;

import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.function.Function;
import org.springframework.boot.actuate.health.Health;
import org.springframework.boot.actuate.health.Status;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The two probes every deployable exposes, at the paths the platform expects.
 *
 * <p>Liveness is deliberately trivial: it answers "is this process still
 * scheduling?" and never touches infrastructure. A liveness probe that dials
 * the database restarts every pod during a database outage, turning one
 * incident into two.
 *
 * <p>Readiness answers "may this process take traffic?" and is built from
 * {@link RequiredConfigHealthIndicator}: DOWN, with HTTP 503, while a required
 * configuration key is missing.
 *
 * <p>This controller is registered by {@link HealthAutoConfiguration}, not by
 * component scanning, because the three services live in three different base
 * packages and none of them should have to know where the health code lives.
 */
@RestController
public final class HealthController {

    private final RequiredConfigHealthIndicator readiness;

    public HealthController(List<String> requiredConfigKeys, Function<String, String> config) {
        this.readiness = new RequiredConfigHealthIndicator(requiredConfigKeys, config);
    }

    @GetMapping("/health/liveness")
    public Map<String, Object> liveness() {
        return Map.of("status", Status.UP.getCode());
    }

    @GetMapping("/health/readiness")
    public ResponseEntity<Map<String, Object>> readiness() {
        Health health = readiness.health();
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("status", health.getStatus().getCode());
        body.putAll(health.getDetails());

        HttpStatus status = Status.UP.equals(health.getStatus())
                ? HttpStatus.OK
                : HttpStatus.SERVICE_UNAVAILABLE;
        return ResponseEntity.status(status).body(body);
    }
}
