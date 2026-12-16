package com.frostloom.market.analytics;

import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Wires the transactional analytics outbox for a deployment hosting Core.
 *
 * <p>The outbox adapter belongs to Commerce Core; deployment modules import
 * this configuration and receive the {@link AnalyticsFactOutbox} port rather
 * than constructing the JDBC writer directly.
 */
@Configuration(proxyBeanMethods = false)
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class AnalyticsOutboxConfiguration {

    @Bean
    public AnalyticsFactOutbox analyticsFactOutbox(DataSource dataSource) {
        return new JdbcAnalyticsFactOutbox(dataSource);
    }
}
