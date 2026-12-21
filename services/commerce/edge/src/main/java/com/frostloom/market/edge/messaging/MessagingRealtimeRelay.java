package com.frostloom.market.edge.messaging;

import org.springframework.scheduling.annotation.Scheduled;

/** Periodically relays shared realtime events to sockets on this replica. */
public final class MessagingRealtimeRelay {

    private final MessagingSocketHandler handler;

    MessagingRealtimeRelay(MessagingSocketHandler handler) {
        this.handler = handler;
    }

    @Scheduled(fixedDelayString = "${market.messaging.realtime-poll-ms:250}")
    public void poll() {
        handler.poll();
    }
}
