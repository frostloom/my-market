package com.frostloom.market.health;

import java.util.List;
import org.springframework.boot.context.properties.ConfigurationProperties;

/**
 * Which configuration keys a service cannot start serving without.
 *
 * <p>Declared per service in {@code application.yml}; the list is empty when a
 * service genuinely needs nothing, and readiness is then UP immediately. The
 * names are property keys, never values, so this object is safe to log.
 */
@ConfigurationProperties("commerce.health")
public record HealthProperties(List<String> requiredConfigKeys) {

    public HealthProperties {
        requiredConfigKeys = requiredConfigKeys == null ? List.of() : List.copyOf(requiredConfigKeys);
    }
}
