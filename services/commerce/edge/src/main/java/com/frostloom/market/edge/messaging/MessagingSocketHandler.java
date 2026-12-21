package com.frostloom.market.edge.messaging;

import com.frostloom.market.messaging.DurableMessage;
import com.frostloom.market.messaging.RealtimeDelivery;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import org.springframework.web.socket.TextMessage;
import org.springframework.web.socket.WebSocketSession;
import org.springframework.web.socket.handler.TextWebSocketHandler;

/**
 * The realtime half of messaging: a session registry and a JSON push.
 *
 * <p>The socket is never the authority. {@link #deliver} is called with a
 * message the durable store has already committed, and a session that fails
 * here has lost only the push — the recipient reads the same message from
 * history. Sessions are keyed by the verified subject the handshake resolved,
 * so a socket cannot be opened under someone else's identity.
 *
 * <p>It implements {@link RealtimeDelivery} so the application service depends
 * on the port, not on this class: the service stays container-free and testable,
 * and a different transport (SSE, long-poll) is a second adapter.
 */
public final class MessagingSocketHandler extends TextWebSocketHandler implements RealtimeDelivery {

    private final MessagingRealtimeEventStore events;
    private final String instanceId = UUID.randomUUID().toString();
    private final Map<String, Set<WebSocketSession>> sessionsBySubject = new ConcurrentHashMap<>();
    private volatile boolean cursorInitialized;
    private long lastEventId;
    private long lastCleanupMillis = System.currentTimeMillis();

    public MessagingSocketHandler() {
        this(null);
    }

    MessagingSocketHandler(MessagingRealtimeEventStore events) {
        this.events = events;
        if (events != null) {
            try {
                this.lastEventId = events.latestId();
                this.cursorInitialized = true;
            } catch (RuntimeException unavailable) {
                // The first scheduled poll retries cursor initialization once
                // the datasource is reachable.
            }
        }
    }

    @Override
    public void afterConnectionEstablished(WebSocketSession session) {
        String subjectId = (String) session.getAttributes().get("subjectId");
        if (subjectId == null || subjectId.isBlank()) {
            // The handshake interceptor should have refused this; refusing here
            // too keeps an unattributed socket from joining a subject's set.
            close(session);
            return;
        }
        sessionsBySubject.computeIfAbsent(subjectId, key -> ConcurrentHashMap.newKeySet())
                .add(session);
    }

    @Override
    public void afterConnectionClosed(WebSocketSession session, org.springframework.web.socket.CloseStatus status) {
        String subjectId = (String) session.getAttributes().get("subjectId");
        if (subjectId != null) {
            Set<WebSocketSession> sessions = sessionsBySubject.get(subjectId);
            if (sessions != null) {
                sessions.remove(session);
            }
        }
    }

    /**
     * Pushes a stored message to its participants that are online.
     *
     * <p>The audience is the conversation's participant set, passed in by the
     * application service. Only subjects in that set are pushed to; a socket
     * that is connected but not a participant receives nothing, so the socket
     * never becomes a passive listener on other people's conversations.
     *
     * <p>Delivery is best-effort by design: the store already has the message,
     * so a failed push is a retry for the transport, never a data loss.
     */
    @Override
    public void deliver(DurableMessage message, List<String> participants) {
        String payload = json(message);
        pushToParticipants(participants, payload);
        if (events != null && participants != null && !participants.isEmpty()) {
            long now = System.currentTimeMillis();
            try {
                for (String subject : participants) {
                    events.append(instanceId, subject, payload, now);
                }
            } catch (RuntimeException unavailable) {
                // The durable message history remains the authority; the
                // client polling fallback and the next send recover delivery.
            }
        }
    }

    /**
     * Relays events appended by other Edge replicas to sockets connected here.
     * The event log is best-effort; a failure leaves history untouched and
     * retries on the next scheduled tick.
     */
    void poll() {
        if (events == null) {
            return;
        }
        try {
            if (!cursorInitialized) {
                lastEventId = events.latestId();
                cursorInitialized = true;
            }
            List<MessagingRealtimeEventStore.StoredEvent> batch = events.after(lastEventId, 200);
            for (MessagingRealtimeEventStore.StoredEvent event : batch) {
                lastEventId = Math.max(lastEventId, event.id());
                if (!instanceId.equals(event.originId())) {
                    pushToSubject(event.subjectId(), event.payloadJson());
                }
            }
            long now = System.currentTimeMillis();
            if (now - lastCleanupMillis >= 60_000) {
                events.deleteOlderThan(now - 3_600_000);
                lastCleanupMillis = now;
            }
        } catch (RuntimeException unavailable) {
            // Retry on the next scheduled poll; each replica keeps its own cursor.
        }
    }

    private void pushToParticipants(List<String> participants, String payload) {
        if (participants == null) {
            return;
        }
        for (String subject : participants) {
            pushToSubject(subject, payload);
        }
    }

    private void pushToSubject(String subject, String payload) {
        Set<WebSocketSession> sessions = sessionsBySubject.get(subject);
        if (sessions != null) {
            sessions.forEach(session -> push(session, payload));
        }
    }

    private static void push(WebSocketSession session, String payload) {
        if (!session.isOpen()) {
            return;
        }
        try {
            synchronized (session) {
                session.sendMessage(new TextMessage(payload));
            }
        } catch (Exception closedMidWrite) {
            // The socket went away between the check and the write; history has
            // the message, so there is nothing to repair here.
        }
    }

    private static String json(DurableMessage message) {
        return "{\"conversationId\":" + message.conversationId()
                + ",\"sequence\":" + message.sequence()
                + ",\"sender\":" + quote(message.senderSubjectId())
                + ",\"body\":" + quote(message.body()) + "}";
    }

    private static String quote(String value) {
        StringBuilder out = new StringBuilder("\"");
        for (char c : value.toCharArray()) {
            switch (c) {
                case '"' -> out.append("\\\"");
                case '\\' -> out.append("\\\\");
                case '\n' -> out.append("\\n");
                case '\r' -> out.append("\\r");
                case '\t' -> out.append("\\t");
                default -> {
                    if (c < 0x20) {
                        out.append(String.format("\\u%04x", (int) c));
                    } else {
                        out.append(c);
                    }
                }
            }
        }
        return out.append('"').toString();
    }

    private static void close(WebSocketSession session) {
        try {
            session.close(org.springframework.web.socket.CloseStatus.POLICY_VIOLATION);
        } catch (Exception ignored) {
            // Nothing to do: the session was never registered.
        }
    }

    /** Test hook: how many sessions a subject has open. */
    int sessionCount(String subjectId) {
        Set<WebSocketSession> sessions = sessionsBySubject.get(subjectId);
        return sessions == null ? 0 : sessions.size();
    }
}
