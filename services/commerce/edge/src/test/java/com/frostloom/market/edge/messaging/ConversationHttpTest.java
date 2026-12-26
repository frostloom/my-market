package com.frostloom.market.edge.messaging;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.messaging.AttachmentScope;
import com.frostloom.market.messaging.Conversation;
import com.frostloom.market.messaging.ConversationContextPort;
import com.frostloom.market.messaging.ConversationRepository;
import com.frostloom.market.messaging.DurableMessage;
import com.frostloom.market.messaging.DurableMessageService;
import com.frostloom.market.messaging.MessageRepository;
import com.frostloom.market.messaging.ReadCursor;
import com.frostloom.market.messaging.ReadCursorRepository;
import com.frostloom.market.messaging.ShopContactDirectory;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.context.annotation.Bean;
import org.springframework.http.MediaType;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.jwt.JwtDecoder;
import org.springframework.test.web.servlet.MockMvc;

/**
 * The conversation routes, through the real filter chain.
 *
 * <p>What this adds over the service tests: the caller is the token's subject
 * in every route (a body field cannot substitute), and participation is read
 * from the conversation's snapshot — so a stranger who guesses an id is
 * refused by the same rule that lets a participant read it.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=false",
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    // No reachable server: the beans are built and the controllers exist, and
    // the stores below replace the JDBC adapters this test does not exercise.
    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/commerce?connectTimeout=50",
    "spring.datasource.username=commerce",
    "spring.datasource.password=commerce"
})
@AutoConfigureMockMvc
class ConversationHttpTest {

    private static final String ISSUER = "https://issuer.example/realms/my-market";
    private static final String BUYER = "chat-buyer-1";
    private static final String OWNER = "chat-owner-1";
    private static final String STRANGER = "chat-stranger-1";
    private static final long SHOP = 21L;
    private static final long ORDER = 8101L;

    @TestConfiguration(proxyBeanMethods = false)
    static class Stub {
        static final Map<String, List<String>> TOKENS = Map.of(
                "buyer-token", List.of(BUYER, "customer"),
                "owner-token", List.of(OWNER, "customer", "merchant-user"),
                "stranger-token", List.of(STRANGER, "customer"));

        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                List<String> claims = TOKENS.get(token);
                if (claims == null) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException("stub");
                }
                return Jwt.withTokenValue(token)
                        .header("alg", "RS256")
                        .claim("sub", claims.get(0))
                        .claim("iss", ISSUER)
                        .claim("aud", List.of("my-market-api"))
                        .claim("realm_access", Map.of("roles", claims.subList(1, claims.size())))
                        .issuedAt(Instant.parse("2026-12-06T09:00:00Z"))
                        .expiresAt(Instant.parse("2030-01-01T00:00:00Z"))
                        .build();
            };
        }

        @Bean
        @org.springframework.context.annotation.Primary
        ConversationRepository conversations() {
            return new InMemoryConversations();
        }

        @Bean
        @org.springframework.context.annotation.Primary
        MessageRepository messages() {
            return new InMemoryMessages();
        }

        @Bean
        @org.springframework.context.annotation.Primary
        ReadCursorRepository cursors() {
            return new InMemoryCursors();
        }

        @Bean
        @org.springframework.context.annotation.Primary
        ShopContactDirectory contacts() {
            return shopId -> SHOP == shopId ? List.of(OWNER) : List.of();
        }

        @Bean
        @org.springframework.context.annotation.Primary
        ConversationContextPort contexts() {
            return new ConversationContextPort() {
                @Override
                public Optional<OrderContext> order(long orderId) {
                    return orderId == ORDER
                            ? Optional.of(new OrderContext(BUYER, SHOP))
                            : Optional.empty();
                }

                @Override
                public Optional<Long> shopOfProduct(long productId) {
                    return Optional.empty();
                }

                @Override
                public Optional<OrderContext> afterSale(long afterSaleId) {
                    return Optional.empty();
                }
            };
        }

        @Bean
        @org.springframework.context.annotation.Primary
        MessagingSocketHandler socketHandler() {
            // The socket is a separate concern; this handler pushes to nobody,
            // so the HTTP behaviour is what is under test.
            return new MessagingSocketHandler();
        }

        @Bean
        @org.springframework.context.annotation.Primary
        AttachmentScope attachments() {
            return (conversationId, ref) -> ref.startsWith("att:" + conversationId + ":");
        }

        @Bean
        @org.springframework.context.annotation.Primary
        AuditTrail audit() {
            return new AuditTrail() {
                @Override
                public void record(Entry entry) {
                }

                @Override
                public List<Entry> entriesFor(String objectType, long objectId) {
                    return List.of();
                }
            };
        }

        @Bean
        @org.springframework.context.annotation.Primary
        DurableMessageService testMessaging(ConversationRepository conversations,
                MessageRepository messages, MessagingSocketHandler delivery,
                AttachmentScope attachments, ShopContactDirectory contacts,
                ReadCursorRepository cursors, AuditTrail audit,
                ConversationContextPort contexts) {
            return new DurableMessageService(conversations, messages, delivery, attachments,
                    contacts, cursors, audit, contexts);
        }
    }

    @Autowired
    private MockMvc mvc;

    @Autowired
    private InMemoryMessages messages;

    /**
     * The whole thread: the buyer drafts, opens, sends, reads; the shop owner is
     * snapshotted at open, reads and answers; a stranger is refused.
     *
     * <p>Fails if the draft is not findable, if open does not admit the shop's
     * contacts, if the send is not stored and readable, or if participation is
     * not what gates the read.
     */
    @Test
    void aBuyerDraftsOpensSendsAndTheShopAnswers() throws Exception {
        long conversationId = draft("buyer-token", "ORDER", ORDER, "chat-op-1");

        mvc.perform(get("/api/conversations").header("Authorization", "Bearer buyer-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.conversationId == " + conversationId + ")].status")
                        .value("DRAFT"));
        mvc.perform(get("/api/conversations").header("Authorization", "Bearer owner-token"))
                .andExpect(jsonPath("$[?(@.conversationId == " + conversationId + ")]").isEmpty());

        mvc.perform(post("/api/conversations/" + conversationId + "/open")
                        .header("Authorization", "Bearer buyer-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("ACTIVE"))
                .andExpect(jsonPath("$.participants").isArray());

        // The owner was snapshotted at open and can now see the thread.
        mvc.perform(get("/api/conversations").header("Authorization", "Bearer owner-token"))
                .andExpect(jsonPath("$[?(@.conversationId == " + conversationId + ")].status")
                        .value("ACTIVE"));

        mvc.perform(post("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer buyer-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"clientMessageId\":\"m-1\",\"body\":\"在吗\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.body").value("在吗"))
                .andExpect(jsonPath("$.sequence").value(1))
                .andExpect(jsonPath("$.createdAt").value("2026-12-01T00:00:00Z"));

        mvc.perform(post("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer owner-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"clientMessageId\":\"m-1\",\"body\":\"在的\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.sequence").value(2));

        mvc.perform(get("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer buyer-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[0].body").value("在吗"))
                .andExpect(jsonPath("$[1].body").value("在的"));

        // After the first sequence, only the second remains.
        mvc.perform(get("/api/conversations/" + conversationId + "/messages?after=1")
                        .header("Authorization", "Bearer buyer-token"))
                .andExpect(jsonPath("$").isArray())
                .andExpect(jsonPath("$[0].sequence").value(2));
    }

    /**
     * Fails if a stranger can read or write a thread they are not in. The id is
     * guessable; participation is the fence.
     */
    @Test
    void aStrangerCannotReadOrSend() throws Exception {
        long conversationId = opened("chat-op-2");

        mvc.perform(get("/api/conversations/" + conversationId)
                        .header("Authorization", "Bearer stranger-token"))
                .andExpect(status().isForbidden());
        mvc.perform(get("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer stranger-token"))
                .andExpect(status().isForbidden());
        mvc.perform(post("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer stranger-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"clientMessageId\":\"m-x\",\"body\":\"偷看\"}"))
                .andExpect(status().isForbidden());
    }

    /**
     * Fails if the sender is a body field. The message records the token's
     * subject, not the one the caller typed.
     */
    @Test
    void theSenderIsTheVerifiedSubject() throws Exception {
        long conversationId = opened("chat-op-3");

        mvc.perform(post("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer buyer-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"clientMessageId\":\"m-1\",\"body\":\"在吗\","
                                + "\"sender\":\"forged\",\"senderSubjectId\":\"forged\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.sender").value(BUYER));
    }

    /**
     * Fails if a retried send writes a second message. The client message id is
     * the deduplicator, and the retry returns the stored row.
     */
    @Test
    void aRetriedSendReturnsTheSameMessage() throws Exception {
        long conversationId = opened("chat-op-4");

        String first = mvc.perform(post("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer buyer-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"clientMessageId\":\"m-1\",\"body\":\"在吗\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        String replay = mvc.perform(post("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer buyer-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"clientMessageId\":\"m-1\",\"body\":\"在吗\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();

        var mapper = new com.fasterxml.jackson.databind.ObjectMapper();
        org.junit.jupiter.api.Assertions.assertEquals(
                mapper.readTree(first).get("messageId").asLong(),
                mapper.readTree(replay).get("messageId").asLong());

        // The service must recognise the replay itself, before append: the
        // store's duplicate-key path would also return the stored row, so a
        // service that asked the store every time would pass a message-id
        // check while doing a write per retry.
        org.junit.jupiter.api.Assertions.assertEquals(1, messages.appendsFor(conversationId),
                "a retried send must not reach the store twice");

        mvc.perform(get("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer buyer-token"))
                .andExpect(jsonPath("$.length()").value(1));
    }

    /**
     * Fails if a blocked conversation still accepts messages, or if the block
     * makes its history unreadable. Blocking refuses new sends; the stored
     * history stays readable.
     */
    @Test
    void aBlockedConversationRefusesSendsButKeepsHistory() throws Exception {
        long conversationId = opened("chat-op-5");
        mvc.perform(post("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer buyer-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"clientMessageId\":\"m-1\",\"body\":\"在吗\"}"))
                .andExpect(status().isCreated());

        mvc.perform(post("/api/conversations/" + conversationId + "/block")
                        .header("Authorization", "Bearer buyer-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"reason\":\"骚扰\"}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("BLOCKED"))
                .andExpect(jsonPath("$.blockedBy").value(BUYER));

        mvc.perform(post("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer owner-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"clientMessageId\":\"m-2\",\"body\":\"在的\"}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("ILLEGAL_STATE"));

        mvc.perform(get("/api/conversations/" + conversationId + "/messages")
                        .header("Authorization", "Bearer owner-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.length()").value(1));

        // Only the blocker may lift it.
        mvc.perform(post("/api/conversations/" + conversationId + "/unblock")
                        .header("Authorization", "Bearer owner-token"))
                .andExpect(status().isForbidden());
        mvc.perform(post("/api/conversations/" + conversationId + "/unblock")
                        .header("Authorization", "Bearer buyer-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("ACTIVE"));
    }

    /**
     * Fails if a conversation can be drafted about someone else's order. The
     * context is checked against the order fact, not trusted from the body.
     */
    @Test
    void aDraftAboutSomeoneElsesOrderIsRefused() throws Exception {
        mvc.perform(post("/api/conversations")
                        .header("Authorization", "Bearer stranger-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"contextKind\":\"ORDER\",\"contextRef\":" + ORDER
                                + ",\"shopId\":" + SHOP + ",\"operationId\":\"chat-op-6\"}"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /** Fails if a create without the client's operation id is accepted. */
    @Test
    void aDraftWithoutACommandKeyIsRefused() throws Exception {
        mvc.perform(post("/api/conversations")
                        .header("Authorization", "Bearer buyer-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"contextKind\":\"ORDER\",\"contextRef\":" + ORDER
                                + ",\"shopId\":" + SHOP + "}"))
                .andExpect(status().isBadRequest())
                .andExpect(jsonPath("$.error.code").value("BAD_REQUEST"));
    }

    /** No token reads the local user's (empty) conversation list. */
    @Test
    void noTokenReadsLocalConversations() throws Exception {
        mvc.perform(get("/api/conversations")).andExpect(status().isOk());
    }

    // ---- helpers ----

    private long draft(String token, String kind, long contextRef, String operationId)
            throws Exception {
        String body = mvc.perform(post("/api/conversations")
                        .header("Authorization", "Bearer " + token)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"contextKind\":\"" + kind + "\",\"contextRef\":" + contextRef
                                + ",\"shopId\":" + SHOP + ",\"operationId\":\"" + operationId + "\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        return new com.fasterxml.jackson.databind.ObjectMapper().readTree(body)
                .get("conversationId").asLong();
    }

    private long opened(String operationId) throws Exception {
        long conversationId = draft("buyer-token", "ORDER", ORDER, operationId);
        mvc.perform(post("/api/conversations/" + conversationId + "/open")
                        .header("Authorization", "Bearer buyer-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isOk());
        return conversationId;
    }

    // ---- fakes ----

    static final class InMemoryConversations implements ConversationRepository {
        private final Map<Long, Conversation> rows = new LinkedHashMap<>();
        private final Map<String, Long> draftKeys = new HashMap<>();
        private long next = 1;

        @Override
        public Optional<Long> findDraftKey(String subjectId, String contextKind, long contextRef,
                String idemKey) {
            return Optional.ofNullable(draftKeys.get(
                    subjectId + "|" + contextKind + "|" + contextRef + "|" + idemKey));
        }

        @Override
        public long insert(Conversation conversation) {
            long id = next++;
            Conversation stored = conversation.withId(id);
            rows.put(id, stored);
            draftKeys.put(stored.initiatorSubjectId() + "|" + stored.contextKind() + "|"
                    + stored.contextRef() + "|" + stored.commandKey(), id);
            return id;
        }

        @Override
        public Optional<Conversation> find(long conversationId) {
            return Optional.ofNullable(rows.get(conversationId));
        }

        @Override
        public List<Conversation> findByParticipant(String subjectId) {
            return rows.values().stream()
                    .filter(c -> c.participant(subjectId))
                    .sorted(Comparator.comparingLong(Conversation::id).reversed())
                    .toList();
        }

        @Override
        public boolean open(long conversationId, List<String> participants, long expectedVersion) {
            Conversation current = rows.get(conversationId);
            if (current == null || !Conversation.DRAFT.equals(current.status())
                    || current.version() != expectedVersion) {
                return false;
            }
            rows.put(conversationId, current.withParticipants(participants, expectedVersion + 1)
                    .withStatus(Conversation.ACTIVE, expectedVersion + 1));
            return true;
        }

        @Override
        public boolean moveStatus(long conversationId, String from, String to,
                long expectedVersion) {
            Conversation current = rows.get(conversationId);
            if (current == null || !current.status().equals(from)
                    || current.version() != expectedVersion) {
                return false;
            }
            rows.put(conversationId, current.withStatus(to, expectedVersion + 1));
            return true;
        }

        @Override
        public boolean block(long conversationId, String blockedBy, long expectedVersion) {
            Conversation current = rows.get(conversationId);
            if (current == null || !Conversation.ACTIVE.equals(current.status())
                    || current.version() != expectedVersion) {
                return false;
            }
            rows.put(conversationId, current.withBlockedBy(blockedBy, expectedVersion + 1));
            return true;
        }
    }

    static final class InMemoryMessages implements MessageRepository {
        private final List<DurableMessage> rows = new ArrayList<>();
        private long next = 1;
        /** How many times append was called, per conversation, replays included. */
        private final Map<Long, Integer> appends = new HashMap<>();

        int appendsFor(long conversationId) {
            return appends.getOrDefault(conversationId, 0);
        }

        @Override
        public Optional<DurableMessage> findByClientId(long conversationId, String senderSubjectId,
                String clientMessageId) {
            return rows.stream()
                    .filter(m -> m.conversationId() == conversationId
                            && m.senderSubjectId().equals(senderSubjectId)
                            && clientMessageId.equals(clientIdOf(m)))
                    .findFirst();
        }

        @Override
        public DurableMessage append(long conversationId, String senderSubjectId,
                String clientMessageId, String body, List<String> attachmentRefs) {
            appends.merge(conversationId, 1, Integer::sum);
            Optional<DurableMessage> replay = findByClientId(conversationId, senderSubjectId,
                    clientMessageId);
            if (replay.isPresent()) {
                return replay.get();
            }
            long sequence = rows.stream()
                    .filter(m -> m.conversationId() == conversationId)
                    .count() + 1;
            DurableMessage stored = new DurableMessage(next++, conversationId, sequence,
                    senderSubjectId, body, attachmentRefs, "2026-12-01T00:00:00Z");
            rows.add(stored);
            clientIds.put(stored.id(), clientMessageId);
            return stored;
        }

        @Override
        public List<DurableMessage> after(long conversationId, long afterSequence, int limit) {
            return rows.stream()
                    .filter(m -> m.conversationId() == conversationId
                            && m.sequence() > afterSequence)
                    .sorted(Comparator.comparingLong(DurableMessage::sequence))
                    .limit(limit)
                    .toList();
        }

        private final Map<Long, String> clientIds = new HashMap<>();

        private String clientIdOf(DurableMessage message) {
            return clientIds.get(message.id());
        }
    }

    static final class InMemoryCursors implements ReadCursorRepository {
        private final Map<String, Long> read = new HashMap<>();

        @Override
        public void save(ReadCursor cursor) {
            read.merge(cursor.conversationId() + "|" + cursor.subjectId(),
                    cursor.lastReadSequence(), Math::max);
        }

        @Override
        public Optional<ReadCursor> find(long conversationId, String subjectId) {
            Long sequence = read.get(conversationId + "|" + subjectId);
            return sequence == null
                    ? Optional.empty()
                    : Optional.of(new ReadCursor(conversationId, subjectId, sequence));
        }
    }
}
