package com.frostloom.market.trade.checkout;

/** Enqueues a durable task in the same transaction as the state it describes. */
public interface OutboxPort {

    /**
     * @param aggregateRef what the event is about, e.g. {@code checkout:42};
     *     the event id is derived from the type and this reference, so a retry
     *     of the same command reproduces it
     */
    void enqueue(String eventType, long aggregateId, String aggregateRef);
}
