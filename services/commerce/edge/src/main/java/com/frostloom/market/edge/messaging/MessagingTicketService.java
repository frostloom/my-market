package com.frostloom.market.edge.messaging;

import java.security.SecureRandom;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.util.Base64;
import java.util.Map;
import java.util.Optional;
import java.util.concurrent.ConcurrentHashMap;

/**
 * Short-lived, single-use tickets for browser WebSocket handshakes.
 *
 * <p>Browsers cannot attach an {@code Authorization} header to {@code new WebSocket(...)},
 * and long-lived access tokens in query strings leak into proxy logs. The browser
 * first asks an authenticated HTTP endpoint for a ticket, then presents it once
 * on the handshake. A ticket names only the verified subject and expires quickly.
 */
public final class MessagingTicketService {

    private static final Duration TTL = Duration.ofSeconds(60);

    private final SecureRandom random = new SecureRandom();
    private final Map<String, Ticket> tickets = new ConcurrentHashMap<>();
    private final Clock clock;

    public MessagingTicketService() {
        this(Clock.systemUTC());
    }

    public MessagingTicketService(Clock clock) {
        this.clock = clock;
    }

    public Issued issue(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("a socket ticket needs a subject");
        }
        long now = clock.millis();
        tickets.entrySet().removeIf(entry -> entry.getValue().expiresAtMillis() <= now);
        byte[] bytes = new byte[32];
        random.nextBytes(bytes);
        String raw = Base64.getUrlEncoder().withoutPadding().encodeToString(bytes);
        Instant expiresAt = Instant.ofEpochMilli(now + TTL.toMillis());
        tickets.put(raw, new Ticket(subjectId, expiresAt.toEpochMilli()));
        return new Issued(raw, expiresAt);
    }

    public Optional<String> consume(String raw) {
        if (raw == null || raw.isBlank()) {
            return Optional.empty();
        }
        Ticket ticket = tickets.remove(raw);
        if (ticket == null || ticket.expiresAtMillis() <= clock.millis()) {
            return Optional.empty();
        }
        return Optional.of(ticket.subjectId());
    }

    public record Issued(String ticket, Instant expiresAt) {
    }

    private record Ticket(String subjectId, long expiresAtMillis) {
    }
}
