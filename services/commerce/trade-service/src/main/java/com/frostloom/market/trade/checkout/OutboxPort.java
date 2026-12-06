package com.frostloom.market.trade.checkout;

/** Enqueues a durable task in the same transaction as the state it describes. */
public interface OutboxPort {

    void enqueue(String eventType, String payload);
}
