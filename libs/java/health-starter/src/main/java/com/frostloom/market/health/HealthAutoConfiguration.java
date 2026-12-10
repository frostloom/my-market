package com.frostloom.market.health;

import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.beans.factory.ObjectProvider;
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
 *
 * <p>The datasource is looked up rather than required: the services build their
 * own sources only when a URL is configured, and a service that has none must
 * not fail to start here. When one exists, readiness checks that it answers —
 * the check that catches a stopped database, which configuration presence alone
 * does not.
 */
@AutoConfiguration
@EnableConfigurationProperties(HealthProperties.class)
public class HealthAutoConfiguration {

    @Bean
    HealthController healthController(HealthProperties properties, Environment environment,
            ObjectProvider<DataSource> dataSources) {
        DataSource dataSource = dataSources.getIfUnique();
        return new HealthController(properties.requiredConfigKeys(), environment::getProperty,
                Optional.ofNullable(dataSource).map(ConnectivityHealthIndicator::new));
    }
}
