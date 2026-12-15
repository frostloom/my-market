package com.frostloom.market.trade.analytics;

import javax.sql.DataSource;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Conditional;
import org.springframework.context.annotation.Configuration;
import org.springframework.scheduling.annotation.Scheduled;

/**
 * Wires the Kafka relay for the analytics outbox.
 *
 * <p>Everything here is conditional on configured bootstrap servers. Without
 * them outbox rows stay PENDING: a relay that silently retired rows no broker
 * saw would lose facts, and a failing relay would add noise to a healthy trade
 * service.
 */
@Configuration
public class AnalyticsKafkaConfiguration {

    @Bean
    @Conditional(AnalyticsKafkaConfigured.class)
    public JdbcAnalyticsRelayStore analyticsRelayStore(DataSource dataSource) {
        return new JdbcAnalyticsRelayStore(dataSource);
    }

    @Bean(destroyMethod = "close")
    @Conditional(AnalyticsKafkaConfigured.class)
    public KafkaAnalyticsSender analyticsKafkaSender(
            @Value("${commerce.analytics.kafka-brokers}") String brokers) {
        return new KafkaAnalyticsSender(brokers);
    }

    @Bean
    @Conditional(AnalyticsKafkaConfigured.class)
    public AnalyticsFactRelay analyticsFactRelay(JdbcAnalyticsRelayStore store,
            KafkaAnalyticsSender sender) {
        return new AnalyticsFactRelay(store, sender);
    }

    @Bean
    @Conditional(AnalyticsKafkaConfigured.class)
    public AnalyticsFactRelaySweep analyticsFactRelaySweep(AnalyticsFactRelay relay,
            @Value("${commerce.analytics.batch-size:100}") int batchSize) {
        return new AnalyticsFactRelaySweep(relay, batchSize);
    }

    /** Runs the relay on a fixed delay; the row, not the tick, is the authority. */
    public static final class AnalyticsFactRelaySweep {
        private final AnalyticsFactRelay relay;
        private final int batchSize;

        AnalyticsFactRelaySweep(AnalyticsFactRelay relay, int batchSize) {
            this.relay = relay;
            this.batchSize = batchSize;
        }

        @Scheduled(fixedDelayString = "${commerce.analytics.outbox-sweep-ms:2000}")
        public void run() {
            relay.sweep(batchSize);
        }
    }
}
