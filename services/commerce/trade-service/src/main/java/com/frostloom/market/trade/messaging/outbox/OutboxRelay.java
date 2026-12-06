package com.frostloom.market.trade.messaging.outbox;

import java.util.List;

/**
 * Relays the outbox to the broker.
 *
 * <p>The row is the authority, not the send. A successful send marks the row
 * SENT; a send whose outcome is unknown leaves it PENDING, so the next sweep
 * re-sends the same event id and the consumer's inbox recognises it as already
 * applied. That is why at-least-once delivery is safe here.
 */
public final class OutboxRelay {

    private final OutboxStore store;
    private final EventSender sender;

    public OutboxRelay(OutboxStore store, EventSender sender) {
        this.store = store;
        this.sender = sender;
    }

    /**
     * Sends up to {@code limit} pending events.
     *
     * <p>Returns how many were acknowledged. A send that is unknown is counted
     * as not acknowledged and the sweep continues: one stuck event must not
     * block the ones behind it.
     */
    public int sweep(int limit) {
        List<OutboxEvent> pending = store.pending(limit);
        int acknowledged = 0;
        for (OutboxEvent event : pending) {
            try {
                sender.send(event);
                store.markSent(event.eventId());
                acknowledged++;
            } catch (EventSender.SendUnknownException unknown) {
                // The broker may or may not have it. Keep the row pending so
                // the same id is re-sent; the consumer deduplicates.
                store.recordAttempt(event.eventId());
            }
        }
        return acknowledged;
    }
}
