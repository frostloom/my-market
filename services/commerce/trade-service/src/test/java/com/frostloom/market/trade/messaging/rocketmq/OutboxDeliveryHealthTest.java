package com.frostloom.market.trade.messaging.rocketmq;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import com.frostloom.market.trade.messaging.outbox.OutboxStore;
import java.util.List;
import org.junit.jupiter.api.Test;

/**
 * The readiness signal must reflect delivery, not configuration.
 *
 * <p>A configured endpoint says where the broker is, not whether it accepted
 * anything. The indicator reports the last delivery outcome and whether intents
 * are waiting, and it never dials: a probe that connects to the broker turns the
 * broker's outage into a restart loop for a service that can still take orders.
 */
class OutboxDeliveryHealthTest {

    @Test
    void aServiceThatHasDeliveredNothingYetReportsNoFailure() {
        OutboxDeliveryHealth health = new OutboxDeliveryHealth(new EmptyStore(), () -> null);

        assertEquals("UP", health.health().getStatus().getCode());
        assertNull(health.health().getDetails().get("lastDeliveryError"));
        assertFalse((Boolean) health.health().getDetails().get("pending"));
    }

    @Test
    void aFailedDeliveryIsReportedAndKeepsTheServiceUp() {
        OutboxDeliveryHealth health = new OutboxDeliveryHealth(new EmptyStore() {
            @Override
            public List<OutboxEvent> pending(int limit) {
                return List.of(new OutboxEvent("e1", "FULFILLMENT_DUE", 1L, "{}", "PENDING"));
            }
        }, () -> "connection refused");

        assertEquals("UP", health.health().getStatus().getCode(),
                "an undeliverable outbox is not a reason to stop taking orders");
        assertEquals("connection refused", health.health().getDetails().get("lastDeliveryError"));
        assertTrue((Boolean) health.health().getDetails().get("pending"));
    }

    private static class EmptyStore implements OutboxStore {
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
