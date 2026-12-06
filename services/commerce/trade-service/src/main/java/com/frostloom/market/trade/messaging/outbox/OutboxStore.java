package com.frostloom.market.trade.messaging.outbox;

import java.util.List;

/**
 * Reads and retires the outbox rows a relay is responsible for.
 *
 * <p>RocketMQ accepting a message is not business completion. A row stays
 * PENDING until the broker's acknowledgement arrives, and a send whose outcome
 * is unknown leaves the row PENDING so the next sweep re-sends it with the same
 * event id.
 */
public interface OutboxStore {

    /** The oldest pending events, in insertion order. */
    List<OutboxEvent> pending(int limit);

    /** The broker acknowledged this event; it will not be sent again. */
    void markSent(String eventId);

    /** A send attempt failed or its outcome is unknown; it stays pending. */
    void recordAttempt(String eventId);
}
