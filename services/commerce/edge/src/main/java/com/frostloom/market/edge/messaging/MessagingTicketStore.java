package com.frostloom.market.edge.messaging;

import java.util.Optional;

/** Shared storage for short-lived WebSocket handshake tickets. */
interface MessagingTicketStore {

    void deleteExpired(long nowMillis);

    void save(String ticket, String subjectId, long expiresAtMillis);

    Optional<StoredTicket> consume(String ticket);

    record StoredTicket(String subjectId, long expiresAtMillis) {
    }
}
