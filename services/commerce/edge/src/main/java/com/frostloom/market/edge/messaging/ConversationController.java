package com.frostloom.market.edge.messaging;

import com.frostloom.market.messaging.Conversation;
import com.frostloom.market.messaging.DurableMessage;
import com.frostloom.market.messaging.DurableMessageService;
import com.frostloom.market.security.PrincipalContext;
import java.util.List;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/**
 * The HTTP half of messaging: conversations and their durable history.
 *
 * <p>The socket carries a copy of a message the store already committed; it is
 * not a way in. Everything a client needs to start a thread, read it, or send
 * into it is here, so a client with no working socket still functions and a
 * reloaded page still finds its history.
 *
 * <p>The caller is the verified subject in every route. Participation is the
 * permission: the service reads it from the conversation's participant snapshot,
 * so a thread the caller is not in is refused whether they name its id or not.
 * A {@code subjectId} in a body is accepted and ignored.
 *
 * <p>This lives in the edge because the conversation tables are the edge's
 * schema. Trade holds orders and after-sales, which a conversation may be
 * <em>about</em>; the context adapter reads them as values, never joins.
 */
@RestController
// Gated on the same key as the wiring: without a datasource there is no
// service bean, and a controller that required one would fail the context.
// @ConditionalOnBean is not usable here — on a component-scanned controller
// it is evaluated before the configuration beans are registered, so it
// silently removes the endpoint even when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/conversations")
public class ConversationController {

    private final DurableMessageService messages;

    public ConversationController(DurableMessageService messages) {
        this.messages = messages;
    }

    /**
     * The caller's conversations, newest first.
     *
     * <p>Includes drafts: the initiator is a draft's only participant, and it is
     * the only way they can find it to open it.
     */
    @GetMapping
    public ResponseEntity<List<ConversationView>> mine(PrincipalContext principal) {
        return ResponseEntity.ok(messages.myConversations(principal.subjectId()).stream()
                .map(ConversationView::of).toList());
    }

    /**
     * Creates a draft about a product, order or after-sale case.
     *
     * <p>{@code operationId} is the command key: a retried create returns the
     * draft it already wrote. The shop is part of the request because the
     * context may not imply it (a product does, an order does), and the service
     * checks the context against that shop.
     */
    @PostMapping
    public ResponseEntity<ConversationView> create(PrincipalContext principal,
            @RequestBody CreateRequest request) {
        String operationId = request.operationId();
        if (operationId == null || operationId.isBlank()) {
            throw new IllegalArgumentException("a conversation needs the client's operation id");
        }
        long conversationId = messages.createDraft(principal.subjectId(), request.contextKind(),
                request.contextRef(), request.shopId(), operationId);
        return ResponseEntity.status(HttpStatus.CREATED)
                .body(ConversationView.of(require(conversationId, principal.subjectId())));
    }

    /** One conversation's header. Participation is the permission. */
    @GetMapping("/{conversationId}")
    public ResponseEntity<ConversationView> header(PrincipalContext principal,
            @PathVariable long conversationId) {
        return ResponseEntity.ok(
                ConversationView.of(messages.conversation(conversationId, principal.subjectId())));
    }

    /**
     * Opens a draft, snapshotting the shop's current contacts.
     *
     * <p>The version is the one the page read; a stale one is refused rather
     * than opening a draft another screen already changed.
     */
    @PostMapping("/{conversationId}/open")
    public ResponseEntity<ConversationView> open(PrincipalContext principal,
            @PathVariable long conversationId, @RequestBody VersionRequest request) {
        messages.open(conversationId, principal.subjectId(), request.expectedVersion());
        return ResponseEntity.ok(
                ConversationView.of(messages.conversation(conversationId, principal.subjectId())));
    }

    /**
     * The conversation's durable history after a sequence.
     *
     * <p>{@code after} is the last sequence the client already has; a client
     * that lost its place asks from 0. The limit is the server's to cap.
     */
    @GetMapping("/{conversationId}/messages")
    public ResponseEntity<List<MessageView>> history(PrincipalContext principal,
            @PathVariable long conversationId,
            @RequestParam(name = "after", defaultValue = "0") long after,
            @RequestParam(name = "limit", defaultValue = "50") int limit) {
        return ResponseEntity.ok(messages.history(conversationId, principal.subjectId(), after,
                limit).stream().map(MessageView::of).toList());
    }

    /**
     * Stores a message and pushes it to the conversation's participants.
     *
     * <p>The client message id is the deduplicator: a retried send returns the
     * stored message rather than writing a second one. The body never carries
     * the sender — that is the token.
     */
    @PostMapping("/{conversationId}/messages")
    public ResponseEntity<MessageView> send(PrincipalContext principal,
            @PathVariable long conversationId, @RequestBody SendRequest request) {
        String clientMessageId = request.clientMessageId();
        if (clientMessageId == null || clientMessageId.isBlank()) {
            throw new IllegalArgumentException("a message needs the client's message id");
        }
        DurableMessage stored = messages.send(conversationId, principal.subjectId(),
                clientMessageId, request.body(),
                request.attachmentRefs() == null ? List.of() : request.attachmentRefs());
        return ResponseEntity.status(HttpStatus.CREATED).body(MessageView.of(stored));
    }

    /** Blocks the conversation. New sends are refused; history stays readable. */
    @PostMapping("/{conversationId}/block")
    public ResponseEntity<ConversationView> block(PrincipalContext principal,
            @PathVariable long conversationId, @RequestBody BlockRequest request) {
        messages.block(conversationId, principal.subjectId(), request.reason());
        return ResponseEntity.ok(
                ConversationView.of(messages.conversation(conversationId, principal.subjectId())));
    }

    /** Lifts the block. Only the participant who set it may. */
    @PostMapping("/{conversationId}/unblock")
    public ResponseEntity<ConversationView> unblock(PrincipalContext principal,
            @PathVariable long conversationId) {
        messages.unblock(conversationId, principal.subjectId());
        return ResponseEntity.ok(
                ConversationView.of(messages.conversation(conversationId, principal.subjectId())));
    }

    /** Closes the conversation. CLOSED is terminal. */
    @PostMapping("/{conversationId}/close")
    public ResponseEntity<ConversationView> close(PrincipalContext principal,
            @PathVariable long conversationId) {
        messages.close(conversationId, principal.subjectId());
        return ResponseEntity.ok(
                ConversationView.of(messages.conversation(conversationId, principal.subjectId())));
    }

    /** Records the caller's read position. Monotonic: it never moves backwards. */
    @PostMapping("/{conversationId}/read")
    public ResponseEntity<Void> markRead(PrincipalContext principal,
            @PathVariable long conversationId, @RequestBody ReadRequest request) {
        messages.markRead(conversationId, principal.subjectId(), request.sequence());
        return ResponseEntity.noContent().build();
    }

    private Conversation require(long conversationId, String subjectId) {
        return messages.conversation(conversationId, subjectId);
    }

    /**
     * A create. {@code subjectId} is accepted and ignored: the initiator is the
     * token.
     */
    public record CreateRequest(String contextKind, long contextRef, long shopId,
            String operationId, String subjectId) {
    }

    /** The version the page read. */
    public record VersionRequest(long expectedVersion) {
    }

    /** A send. {@code sender} is never a body field. */
    public record SendRequest(String clientMessageId, String body, List<String> attachmentRefs) {
    }

    /** Why a conversation was blocked. */
    public record BlockRequest(String reason) {
    }

    /** The last sequence the caller has read. */
    public record ReadRequest(long sequence) {
    }

    /**
     * A conversation as its participants see it.
     *
     * <p>The participant list is included: a thread's members are how a page
     * knows who it is talking to, and every reader of this view is already one
     * of them.
     */
    public record ConversationView(long conversationId, String contextKind, long contextRef,
            long shopId, String status, List<String> participants, String blockedBy, long version) {

        static ConversationView of(Conversation conversation) {
            return new ConversationView(conversation.id(), conversation.contextKind(),
                    conversation.contextRef(), conversation.shopId(), conversation.status(),
                    conversation.participants(), conversation.blockedBy(),
                    conversation.version());
        }
    }

    /** One stored message. */
    public record MessageView(long messageId, long conversationId, long sequence, String sender,
            String body, List<String> attachmentRefs, String createdAt) {

        static MessageView of(DurableMessage message) {
            return new MessageView(message.id(), message.conversationId(), message.sequence(),
                    message.senderSubjectId(), message.body(), message.attachmentRefs(),
                    message.createdAt());
        }
    }
}
