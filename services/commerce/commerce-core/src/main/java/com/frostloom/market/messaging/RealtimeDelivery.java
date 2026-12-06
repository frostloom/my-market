package com.frostloom.market.messaging;

/**
 * The WebSocket's only job: push an already-stored message.
 *
 * <p>It is called after the store commits, and its failure is not the message's
 * failure — the recipient will read the same message from history.
 */
public interface RealtimeDelivery {

    void deliver(DurableMessage message);
}
