package com.frostloom.market.health;

import org.springframework.boot.autoconfigure.AutoConfiguration;
import org.springframework.boot.context.properties.EnableConfigurationProperties;
import org.springframework.context.annotation.Bean;
import org.springframework.core.env.Environment;

/**
 * Registers the health surface in whichever service puts this module on its
 * classpath.
 *
 * <p>Auto-configuration rather than component scanning: the three services sit
 * in {@code com.frostloom.market.{edge,core,trade}} and none of them should
 * have to widen its scan to a package it does not own.
 */
@AutoConfiguration
@EnableConfigurationProperties(HealthProperties.class)
public class HealthAutoConfiguration {

    @Bean
    HealthController healthController(HealthProperties properties, Environment environment) {
        return new HealthController(properties.requiredConfigKeys(), environment::getProperty);
    }
}
