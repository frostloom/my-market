package com.frostloom.market.edge.messaging;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.messaging.DurableMessage;
import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.Test;
import org.springframework.security.authentication.UsernamePasswordAuthenticationToken;
import org.springframework.security.core.context.SecurityContextHolder;
import org.springframework.web.socket.WebSocketSession;

/**
 * The socket is a delivery seam, not an authority.
 *
 * <p>A handshake with no verified principal is refused, and a message is only
 * ever pushed from a record the durable store already produced. These are the
 * two properties that keep the WebSocket from becoming a second, weaker read
 * path into conversations.
 */
class MessagingSocketTest {

    @AfterEach
    void clearContext() {
        SecurityContextHolder.clearContext();
    }

    private static PrincipalContext principal(String subjectId) {
        return new PrincipalContext(subjectId, "issuer", List.of("customer"),
                Instant.parse("2027-01-01T00:00:00Z"), false);
    }

    private static Map<String, Object> attributes(PrincipalContext principal) {
        Map<String, Object> details = new HashMap<>();
        details.put("principal", principal);
        SecurityContextHolder.getContext().setAuthentication(
                new UsernamePasswordAuthenticationToken(principal.subjectId(), "n/a", List.of()) {{
                    setDetails(details);
                }});
        return new HashMap<>();
    }

    /**
     * Fails if a handshake without a verified principal is admitted. A socket
     * that identifies nobody must not join a subject's session set.
     */
    @Test
    void anUnauthenticatedHandshakeIsRefused() {
        SubjectHandshakeInterceptor interceptor = new SubjectHandshakeInterceptor();

        boolean admitted = interceptor.beforeHandshake(null, null, null, new HashMap<>());

        assertFalse(admitted);
    }

    /**
     * Fails if the subject is read from anywhere but the verified principal.
     * The attribute the handler delivers by is the principal's subject.
     */
    @Test
    void theHandshakeAttributesTheVerifiedSubject() {
        Map<String, Object> attributes = attributes(principal("buyer-1"));
        SubjectHandshakeInterceptor interceptor = new SubjectHandshakeInterceptor();

        assertTrue(interceptor.beforeHandshake(null, null, null, attributes));
        assertEquals("buyer-1", attributes.get("subjectId"));
    }

    /**
     * Fails if delivery is attempted for a session that was never attributed.
     * The handler drops a session with no subject instead of broadcasting to it.
     */
    @Test
    void anUnattributedSessionIsNotRegistered() {
        MessagingSocketHandler handler = new MessagingSocketHandler();
        RecordingSession session = new RecordingSession(new HashMap<>());

        handler.afterConnectionEstablished(session);

        assertEquals(0, handler.sessionCount("buyer-1"));
        assertTrue(session.closed, "the unattributed socket is closed");
    }

    /**
     * Fails if a stored message is not pushed to the open session. The payload
     * carries the conversation and sequence the store assigned.
     */
    @Test
    void aStoredMessageIsPushedToAnOpenSession() {
        MessagingSocketHandler handler = new MessagingSocketHandler();
        Map<String, Object> attributes = new HashMap<>();
        attributes.put("subjectId", "buyer-1");
        RecordingSession session = new RecordingSession(attributes);
        handler.afterConnectionEstablished(session);

        handler.deliver(new DurableMessage(1L, 42L, 7L, "buyer-1", "在吗", List.of(), "2026-12-01T00:00:00Z"),
                List.of("buyer-1", "merchant-9"));

        assertEquals(1, session.sent.size());
        assertTrue(session.sent.get(0).contains("\"conversationId\":42"));
        assertTrue(session.sent.get(0).contains("\"sequence\":7"));
    }

    /**
     * Fails if a message is pushed to a socket whose subject is not a
     * participant of the conversation.
     *
     * <p>Before this test, {@code deliver} broadcast every stored message to
     * every connected session. Buyer A, merely online, would receive buyer B's
     * private message to a merchant. The push must be addressed by the
     * conversation's participant set, not by "whoever is connected".
     */
    @Test
    void aMessageIsNotPushedToANonParticipant() {
        MessagingSocketHandler handler = new MessagingSocketHandler();
        RecordingSession participant = session("buyer-1");
        RecordingSession stranger = session("buyer-2");
        handler.afterConnectionEstablished(participant);
        handler.afterConnectionEstablished(stranger);

        handler.deliver(new DurableMessage(1L, 42L, 7L, "buyer-1", "在吗", List.of(), "2026-12-01T00:00:00Z"),
                List.of("buyer-1", "merchant-9"));

        assertEquals(1, participant.sent.size(), "the participant receives the message");
        assertEquals(0, stranger.sent.size(), "a connected non-participant receives nothing");
    }

    /** Fails if a control character makes the pushed JSON invalid. */
    @Test
    void controlCharactersInTheBodyAreEscaped() throws Exception {
        MessagingSocketHandler handler = new MessagingSocketHandler();
        RecordingSession session = session("buyer-1");
        handler.afterConnectionEstablished(session);

        handler.deliver(new DurableMessage(1L, 42L, 7L, "buyer-1", "a\u0001b\u0000c", List.of(), "2026-12-01T00:00:00Z"),
                List.of("buyer-1"));

        String json = session.sent.get(0);
        var parsed = new com.fasterxml.jackson.databind.ObjectMapper().readTree(json);
        assertEquals("a\u0001b\u0000c", parsed.get("body").asText());
    }

    /**
     * Fails if a socket ticket can be replayed or does not name the subject it
     * was issued to. The browser handshake carries the ticket once.
     */
    @Test
    void aSocketTicketIsSingleUseAndAttributesItsSubject() {
        MessagingTicketService tickets = new MessagingTicketService();
        String raw = tickets.issue("buyer-1").ticket();
        TestHandshakeRequest request = new TestHandshakeRequest("ticket=" + raw);
        SubjectHandshakeInterceptor interceptor = new SubjectHandshakeInterceptor(tickets);
        Map<String, Object> attributes = new HashMap<>();

        assertTrue(interceptor.beforeHandshake(request, null, null, attributes));
        assertEquals("buyer-1", attributes.get("subjectId"));

        Map<String, Object> replayAttributes = new HashMap<>();
        assertFalse(interceptor.beforeHandshake(request, null, null, replayAttributes),
                "a consumed ticket cannot open a second socket");
        assertTrue(replayAttributes.isEmpty());
    }

    /**
     * Fails if a raw query parameter can claim an identity without a verified
     * principal or a ticket minted for one.
     */
    @Test
    void aRawSubjectQueryParameterIsRefused() {
        MessagingTicketService tickets = new MessagingTicketService();
        TestHandshakeRequest request = new TestHandshakeRequest("subjectId=buyer-1");
        SubjectHandshakeInterceptor interceptor = new SubjectHandshakeInterceptor(tickets);
        Map<String, Object> attributes = new HashMap<>();

        assertFalse(interceptor.beforeHandshake(request, null, null, attributes));
        assertTrue(attributes.isEmpty());
    }

    /**
     * Fails if an expired ticket remains usable. Tickets are short-lived so a
     * value captured from a proxy log cannot open a socket later.
     */
    @Test
    void anExpiredTicketIsRefused() {
        java.util.concurrent.atomic.AtomicLong now = new java.util.concurrent.atomic.AtomicLong(
                Instant.parse("2026-12-21T00:00:00Z").toEpochMilli());
        java.time.Clock clock = new java.time.Clock() {
            @Override
            public java.time.ZoneId getZone() {
                return java.time.ZoneOffset.UTC;
            }

            @Override
            public java.time.Clock withZone(java.time.ZoneId zone) {
                return this;
            }

            @Override
            public Instant instant() {
                return Instant.ofEpochMilli(now.get());
            }
        };
        MessagingTicketService tickets = new MessagingTicketService(clock);
        String raw = tickets.issue("buyer-1").ticket();
        now.addAndGet(61_000);
        SubjectHandshakeInterceptor interceptor = new SubjectHandshakeInterceptor(tickets);

        assertFalse(interceptor.beforeHandshake(
                new TestHandshakeRequest("ticket=" + raw), null, null, new HashMap<>()));
    }

    /**
     * Fails if a message stored on one replica is not relayed to a socket
     * connected to another replica. The originating replica must not duplicate
     * its own locally pushed event.
     */
    @Test
    void aReplicaRelaysAnEventAppendedByAnotherReplica() {
        InMemoryRealtimeEventStore events = new InMemoryRealtimeEventStore();
        MessagingSocketHandler replicaA = new MessagingSocketHandler(events);
        MessagingSocketHandler replicaB = new MessagingSocketHandler(events);
        RecordingSession buyerA = session("buyer-1");
        RecordingSession buyerB = session("buyer-1");
        RecordingSession strangerB = session("buyer-2");
        replicaA.afterConnectionEstablished(buyerA);
        replicaB.afterConnectionEstablished(buyerB);
        replicaB.afterConnectionEstablished(strangerB);

        replicaA.deliver(new DurableMessage(1L, 42L, 7L, "buyer-1", "跨副本消息", List.of(), "2026-12-01T00:00:00Z"),
                List.of("buyer-1"));
        replicaB.poll();
        replicaA.poll();

        assertEquals(1, buyerA.sent.size(), "local delivery happens once");
        assertEquals(1, buyerB.sent.size(), "the other replica relays the event");
        assertTrue(buyerB.sent.get(0).contains("\"body\":\"跨副本消息\""));
        assertEquals(0, strangerB.sent.size(), "a non-participant receives nothing");
    }

    private static RecordingSession session(String subjectId) {
        Map<String, Object> attributes = new HashMap<>();
        attributes.put("subjectId", subjectId);
        return new RecordingSession(attributes);
    }

    private static final class TestHandshakeRequest implements org.springframework.http.server.ServerHttpRequest {
        private final java.net.URI uri;

        TestHandshakeRequest(String query) {
            this.uri = java.net.URI.create("ws://localhost/api/messaging/socket?" + query);
        }

        @Override
        public java.net.URI getURI() {
            return uri;
        }

        @Override
        public org.springframework.http.HttpHeaders getHeaders() {
            return new org.springframework.http.HttpHeaders();
        }

        @Override
        public org.springframework.http.HttpMethod getMethod() {
            return org.springframework.http.HttpMethod.GET;
        }


        @Override
        public java.io.InputStream getBody() {
            return java.io.InputStream.nullInputStream();
        }

        @Override
        public Map<String, Object> getAttributes() {
            return new HashMap<>();
        }

        @Override
        public java.security.Principal getPrincipal() {
            return null;
        }

        @Override
        public org.springframework.http.server.ServerHttpAsyncRequestControl getAsyncRequestControl(
                org.springframework.http.server.ServerHttpResponse response) {
            return null;
        }

        @Override
        public java.net.InetSocketAddress getRemoteAddress() {
            return null;
        }

        @Override
        public java.net.InetSocketAddress getLocalAddress() {
            return null;
        }
    }

    /** Minimal in-memory event store shared by two handler instances in tests. */
    private static final class InMemoryRealtimeEventStore implements MessagingRealtimeEventStore {
        private final List<StoredEvent> events = new ArrayList<>();
        private long nextId = 1;

        @Override
        public void append(String originId, String subjectId, String payloadJson, long createdAtMillis) {
            events.add(new StoredEvent(nextId++, originId, subjectId, payloadJson));
        }

        @Override
        public List<StoredEvent> after(long id, int limit) {
            return events.stream().filter(event -> event.id() > id).limit(limit).toList();
        }

        @Override
        public long latestId() {
            return events.isEmpty() ? 0L : events.get(events.size() - 1).id();
        }

        @Override
        public void deleteOlderThan(long cutoffMillis) {
        }
    }

    /** A minimal session that records what was written and whether it was closed. */
    private static final class RecordingSession implements WebSocketSession {
        private final Map<String, Object> attributes;
        private final List<String> sent = new java.util.ArrayList<>();
        private boolean closed;
        private boolean open = true;

        RecordingSession(Map<String, Object> attributes) {
            this.attributes = attributes;
        }

        @Override
        public String getId() {
            return "session-1";
        }

        @Override
        public Map<String, Object> getAttributes() {
            return attributes;
        }

        @Override
        public boolean isOpen() {
            return open;
        }

        @Override
        public void sendMessage(org.springframework.web.socket.WebSocketMessage<?> message) {
            sent.add(String.valueOf(message.getPayload()));
        }

        @Override
        public void close() {
            closed = true;
            open = false;
        }

        @Override
        public void close(org.springframework.web.socket.CloseStatus status) {
            close();
        }

        @Override
        public java.net.URI getUri() {
            return java.net.URI.create("ws://localhost/api/messaging/socket");
        }

        @Override
        public org.springframework.http.HttpHeaders getHandshakeHeaders() {
            return new org.springframework.http.HttpHeaders();
        }

        @Override
        public java.security.Principal getPrincipal() {
            return null;
        }

        @Override
        public java.net.InetSocketAddress getLocalAddress() {
            return null;
        }

        @Override
        public java.net.InetSocketAddress getRemoteAddress() {
            return null;
        }

        @Override
        public String getAcceptedProtocol() {
            return null;
        }

        @Override
        public void setTextMessageSizeLimit(int messageSizeLimit) {
        }

        @Override
        public int getTextMessageSizeLimit() {
            return 0;
        }

        @Override
        public void setBinaryMessageSizeLimit(int messageSizeLimit) {
        }

        @Override
        public int getBinaryMessageSizeLimit() {
            return 0;
        }

        @Override
        public List<org.springframework.web.socket.WebSocketExtension> getExtensions() {
            return List.of();
        }
    }
}
