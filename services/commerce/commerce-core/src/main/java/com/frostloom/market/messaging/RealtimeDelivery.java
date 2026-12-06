package com.frostloom.market.messaging;

import java.util.List;

/**
 * The WebSocket's only job: push an already-stored message to its audience.
 *
 * <p>It is called after the store commits, and its failure is not the message's
 * failure — the recipient will read the same message from history.
 *
 * <p>The audience is the conversation's participant snapshot, passed explicitly.
 * A transport that pushed to "everyone connected" would make every open socket
 * a passive listener on every conversation, so the participant set is a
 * required argument, not something the adapter is trusted to infer.
 */
public interface RealtimeDelivery {

    /**
     * Pushes {@code message} to the subjects in {@code participants} that are
     * connected. Subjects not in the set must receive nothing.
     */
    void deliver(DurableMessage message, List<String> participants);
}
