package com.frostloom.market.trade.messaging.rocketmq;

import com.frostloom.market.trade.messaging.outbox.OutboxRelay;
import com.frostloom.market.trade.messaging.outbox.OutboxStore;
import org.springframework.boot.context.properties.EnableConfigurationProperties;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.scheduling.annotation.Scheduled;

/**
 * Wires the RocketMQ producer and the outbox relay.
 *
 * <p>Everything here is conditional on a configured Proxy endpoint. Without one
 * the relay is absent and rows stay PENDING, which is the honest state: a
 * sender that only pretends to deliver would retire intents no broker saw.
 *
 * <p>The vendor client connects lazily. A broker outage must not stop Trade
 * from taking orders — the outbox row is the durable intent — and readiness
 * reports what the last delivery actually did rather than what was configured.
 */
@Configuration
@EnableConfigurationProperties(RocketMqProperties.class)
public class RocketMqConfiguration {

    /**
     * The 5.x gRPC client seam. It speaks to the Proxy endpoint, not to the
     * NameServer port the broker administration tools use.
     */
    @Bean(destroyMethod = "close")
    @org.springframework.context.annotation.Conditional(RocketMqEndpointConfigured.class)
    public LazyRocketMqClient rocketMqClient(RocketMqProperties properties) {
        properties.validate();
        return new LazyRocketMqClient(properties.getEndpoints(), properties.getTaskTopic());
    }

    @Bean(destroyMethod = "close")
    @org.springframework.context.annotation.Conditional(RocketMqEndpointConfigured.class)
    public RocketMqEventSender rocketMqEventSender(LazyRocketMqClient client,
            RocketMqProperties properties) {
        return new RocketMqEventSender(client, properties.getTaskTopic(),
                new RocketMqEnvelopeCodec(), System::currentTimeMillis);
    }

    @Bean
    @org.springframework.context.annotation.Conditional(RocketMqEndpointConfigured.class)
    public OutboxRelay outboxRelay(OutboxStore outboxStore, RocketMqEventSender sender) {
        return new OutboxRelay(outboxStore, sender);
    }

    @Bean
    @org.springframework.context.annotation.Conditional(RocketMqEndpointConfigured.class)
    public OutboxSweep outboxSweep(OutboxRelay relay, RocketMqProperties properties) {
        return new OutboxSweep(relay, properties.getBatchSize());
    }

    @Bean
    @org.springframework.context.annotation.Conditional(RocketMqEndpointConfigured.class)
    public OutboxDeliveryHealth outboxDeliveryHealth(OutboxStore outboxStore,
            LazyRocketMqClient client) {
        return new OutboxDeliveryHealth(outboxStore, client);
    }

    /** Runs the relay on a fixed delay; the row, not the tick, is the authority. */
    public static final class OutboxSweep {
        private final OutboxRelay relay;
        private final int batchSize;

        OutboxSweep(OutboxRelay relay, int batchSize) {
            this.relay = relay;
            this.batchSize = batchSize;
        }

        @Scheduled(fixedDelayString = "${commerce.trade.outbox-sweep-ms:2000}")
        public void run() {
            relay.sweep(batchSize);
        }
    }

}
