package com.frostloom.market.trade.messaging.rocketmq;

import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import com.frostloom.market.trade.messaging.outbox.OutboxStore;
import java.util.List;
import org.junit.jupiter.api.Test;
import org.springframework.boot.test.context.runner.ApplicationContextRunner;

/** Pins fail-closed Spring wiring: no endpoint means no relay. */
class RocketMqWiringTest {

    private final ApplicationContextRunner context = new ApplicationContextRunner()
            .withUserConfiguration(RocketMqConfiguration.class)
            .withBean(OutboxStore.class, StubStore::new)
            .withPropertyValues("rocketmq.task-topic=commerce_trade_tasks_v1");

    @Test
    void noEndpointMeansNoProducerOrRelay() {
        context.run(app -> {
            assertFalse(app.containsBean("rocketMqClient"));
            assertFalse(app.containsBean("outboxRelay"));
        });
    }

    @Test
    void anEndpointWiresTheClientSenderAndRelayWithoutConnecting() {
        context.withPropertyValues("rocketmq.endpoints=127.0.0.1:28081").run(app -> {
            assertTrue(app.containsBean("rocketMqClient"));
            assertTrue(app.containsBean("rocketMqEventSender"));
            assertTrue(app.containsBean("outboxRelay"));
            // A broker that is down must not fail the application context: the
            // connection is deferred to the first delivery attempt.
            assertTrue(app.getStartupFailure() == null, "context must start without a broker");
        });
    }

    /** An empty store: these tests only ask whether the beans exist. */
    static final class StubStore implements OutboxStore {
        @Override
        public List<OutboxEvent> pending(int limit) {
            return List.of();
        }

        @Override
        public void markSent(String eventId) {
        }

        @Override
        public void recordAttempt(String eventId) {
        }
    }
}
