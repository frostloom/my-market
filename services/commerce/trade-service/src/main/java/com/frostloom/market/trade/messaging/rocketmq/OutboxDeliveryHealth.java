package com.frostloom.market.trade.messaging.rocketmq;

import com.frostloom.market.trade.messaging.outbox.OutboxStore;
import org.springframework.boot.actuate.health.Health;
import org.springframework.boot.actuate.health.HealthIndicator;

/**
 * Reports what the outbox actually did, without dialling the broker.
 *
 * <p>Configuration presence says where the broker is, not whether anything was
 * delivered. This indicator reports the last delivery failure and whether
 * intents are still waiting. It deliberately stays UP when delivery is failing:
 * Trade can still take orders while the broker is down, because the row is the
 * durable intent. A probe that dialled the broker would turn the broker's
 * outage into a restart loop for the service that must survive it.
 */
public final class OutboxDeliveryHealth implements HealthIndicator {

    private final OutboxStore store;
    private final DeliveryStatus status;

    public OutboxDeliveryHealth(OutboxStore store, DeliveryStatus status) {
        this.store = store;
        this.status = status;
    }

    @Override
    public Health health() {
        Health.Builder builder = Health.up();
        String failure = status.lastFailure();
        if (failure != null) {
            builder.withDetail("lastDeliveryError", failure);
        }
        // A bounded peek, not a full count: the probe runs every few seconds and
        // must stay cheap on a large backlog.
        builder.withDetail("pending", !store.pending(1).isEmpty());
        return builder.build();
    }

    /** What the transport last observed; implemented by the lazily connected client. */
    public interface DeliveryStatus {
        /** Why the last delivery failed, or null when the last one was acknowledged. */
        String lastFailure();
    }
}
