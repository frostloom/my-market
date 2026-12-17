package com.frostloom.market.messaging;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Set;

/**
 * Buyer/merchant messaging.
 *
 * <p><b>MySQL is the authority.</b> A message is appended to the durable store
 * first and only then pushed through the socket; a push that fails does not
 * undo the message, and a message the socket showed but the store never kept
 * cannot exist. History and read permission are answered by the store and by
 * participation, never by the socket.
 *
 * <p><b>Participation is the permission.</b> A conversation's participants are
 * snapshotted at open from the shop's current contact directory, so a member
 * removed between draft and open is not admitted. A {@code workspaceId} is a
 * billing mapping copied from an AI tenant conversation and grants nothing.
 *
 * <p><b>Idempotent send.</b> The client message id is the deduplicator: a
 * retried send returns the stored message and delivers it no second time.
 *
 * <p><b>Terminal close.</b> CLOSED is terminal; a new contact is a new
 * conversation, and a closed one cannot be reopened with its retention clock
 * reset. Blocking refuses new sends while keeping the stored history readable,
 * and only the participant who blocked may unblock.
 */
import java.util.NoSuchElementException;

public final class DurableMessageService {

    private static final int MAX_HISTORY = 200;

    private final ConversationRepository conversations;
    private final MessageRepository messages;
    private final RealtimeDelivery delivery;
    private final AttachmentScope attachments;
    private final ShopContactDirectory contacts;
    private final ReadCursorRepository cursors;
    private final AuditTrail audit;
    private final ConversationContextPort contexts;

    public DurableMessageService(ConversationRepository conversations, MessageRepository messages,
            RealtimeDelivery delivery, AttachmentScope attachments, ShopContactDirectory contacts,
            ReadCursorRepository cursors, AuditTrail audit, ConversationContextPort contexts) {
        this.conversations = conversations;
        this.messages = messages;
        this.delivery = delivery;
        this.attachments = attachments;
        this.contacts = contacts;
        this.cursors = cursors;
        this.audit = audit;
        this.contexts = contexts;
    }

    /**
     * Creates a draft conversation about a product, order or after-sale case.
     *
     * <p>The initiator is the verified subject; the shop's contacts are not
     * consulted yet — the draft is not an open channel. A retried create
     * returns the original draft.
     *
     * <p>The context is validated before the draft exists. An order
     * conversation must be about the initiator's own order at the order's own
     * shop; a product conversation's shop is derived from the product. A
     * conversation that names someone else's order would let its participants
     * snapshot a stranger into a private thread about a purchase they never
     * made.
     */
    public long createDraft(String subjectId, String contextKind, long contextRef, long shopId,
            String idemKey) {
        requireSubject(subjectId);
        if (contextKind == null || contextKind.isBlank()) {
            throw new IllegalArgumentException("contextKind must not be blank");
        }
        if (idemKey == null || idemKey.isBlank()) {
            throw new IllegalArgumentException("a conversation needs an idempotency key");
        }
        if (shopId <= 0) {
            throw new IllegalArgumentException("shopId must be positive");
        }
        requireContext(subjectId, contextKind, contextRef, shopId);
        return conversations.findDraftKey(subjectId, contextKind, contextRef, idemKey)
                .orElseGet(() -> conversations.insert(new Conversation(0L, subjectId,
                        contextKind, contextRef, shopId, Conversation.DRAFT, List.of(subjectId),
                        null, null, 1L, idemKey)));
    }

    /**
     * Opens a draft, snapshotting the shop's current contacts.
     *
     * <p>The contact directory is read now, not copied from the draft: a shop
     * member removed since the draft was written must not be admitted.
     */
    public void open(long conversationId, String actorSubjectId, long expectedVersion) {
        Conversation conversation = requireConversation(conversationId);
        if (!conversation.initiatorSubjectId().equals(actorSubjectId)) {
            throw new ForbiddenException(actorSubjectId + " did not create conversation "
                    + conversationId);
        }
        if (!Conversation.DRAFT.equals(conversation.status())) {
            throw new IllegalStateException("conversation " + conversationId + " is "
                    + conversation.status() + ", not a draft");
        }
        Set<String> participants = new LinkedHashSet<>(conversation.participants());
        participants.addAll(contacts.contactableSubjects(conversation.shopId()));
        if (!conversations.open(conversationId, new ArrayList<>(participants), expectedVersion)) {
            throw new OptimisticLockException("conversation " + conversationId
                    + " moved from version " + expectedVersion);
        }
        audit.record(new AuditTrail.Entry(actorSubjectId, "conversation", conversationId,
                "conversation.open", null));
    }

    /**
     * Stores a message, then pushes it.
     *
     * <p>The order is load-bearing: a store that refuses means nothing was
     * delivered, and a delivery that fails leaves the message readable in
     * history. The client message id is the deduplicator, so a retried send
     * returns the stored message and does not deliver twice.
     */
    public DurableMessage send(long conversationId, String senderSubjectId, String clientMessageId,
            String body, List<String> attachmentRefs) {
        Conversation conversation = requireParticipant(conversationId, senderSubjectId);
        // BLOCKED, CLOSED and PURGED all fail this check; only ACTIVE accepts.
        if (!Conversation.ACTIVE.equals(conversation.status())) {
            throw new IllegalStateException("conversation " + conversationId + " is "
                    + conversation.status() + " and accepts no messages");
        }
        if (body == null || body.isBlank()) {
            throw new IllegalArgumentException("body must not be blank");
        }
        if (attachmentRefs != null) {
            for (String ref : attachmentRefs) {
                if (ref == null || ref.isBlank()) {
                    throw new IllegalArgumentException("attachment reference must not be blank");
                }
                if (!attachments.allows(conversationId, ref)) {
                    throw new IllegalStateException("attachment " + ref
                            + " is outside conversation " + conversationId + "'s scope");
                }
            }
        }
        DurableMessage replay = messages
                .findByClientId(conversationId, senderSubjectId, clientMessageId)
                .orElse(null);
        if (replay != null) {
            return replay;
        }
        DurableMessage stored = messages.append(conversationId, senderSubjectId, clientMessageId,
                body, attachmentRefs);
        try {
            // Push only to the conversation's participants: a socket that is
            // merely connected is not an audience.
            delivery.deliver(stored, conversation.participants());
        } catch (RuntimeException socketDown) {
            // The store is the authority; the recipient reads the same message
            // from history. Delivery is retried by the socket layer, not here.
        }
        audit.record(new AuditTrail.Entry(senderSubjectId, "conversation", conversationId,
                "message.send", null));
        return stored;
    }

    /**
     * The caller's conversations, newest first.
     *
     * <p>Participation is the permission, so this lists what the subject may
     * read without the caller naming an id. A draft is included: the initiator
     * is its only participant and needs to find it to open it.
     */
    public List<Conversation> myConversations(String subjectId) {
        requireSubject(subjectId);
        return conversations.findByParticipant(subjectId);
    }

    /**
     * Reads one conversation's header. Participation is the permission.
     *
     * <p>Separate from {@link #history}: the page needs the status, participants
     * and version before it can send, and a header read that also returned
     * history would couple the two limits.
     */
    public Conversation conversation(long conversationId, String readerSubjectId) {
        return requireParticipant(conversationId, readerSubjectId);
    }

    /** Reads durable history after a sequence. Participation is the permission. */
    public List<DurableMessage> history(long conversationId, String readerSubjectId,
            long afterSequence, int limit) {
        requireParticipant(conversationId, readerSubjectId);
        int capped = Math.min(Math.max(limit, 1), MAX_HISTORY);
        return messages.after(conversationId, afterSequence, capped);
    }

    /** Blocks a conversation for its participants. New sends are refused. */
    public void block(long conversationId, String actorSubjectId, String reason) {
        requireParticipant(conversationId, actorSubjectId);
        Conversation conversation = requireConversation(conversationId);
        if (!Conversation.ACTIVE.equals(conversation.status())) {
            throw new IllegalStateException("conversation " + conversationId + " is "
                    + conversation.status() + ", not active");
        }
        if (!conversations.block(conversationId, actorSubjectId, conversation.version())) {
            throw new OptimisticLockException("conversation " + conversationId
                    + " moved from version " + conversation.version());
        }
        audit.record(new AuditTrail.Entry(actorSubjectId, "conversation", conversationId,
                "conversation.block", reason));
    }

    /** Lifts a block. Only the participant who set it may unblock. */
    public void unblock(long conversationId, String actorSubjectId) {
        Conversation conversation = requireParticipant(conversationId, actorSubjectId);
        if (!Conversation.BLOCKED.equals(conversation.status())) {
            throw new IllegalStateException("conversation " + conversationId + " is "
                    + conversation.status() + ", not blocked");
        }
        if (!actorSubjectId.equals(conversation.blockedBy())) {
            throw new ForbiddenException(actorSubjectId + " did not block conversation "
                    + conversationId);
        }
        if (!conversations.moveStatus(conversationId, Conversation.BLOCKED, Conversation.ACTIVE,
                conversation.version())) {
            throw new OptimisticLockException("conversation " + conversationId
                    + " moved from version " + conversation.version());
        }
        audit.record(new AuditTrail.Entry(actorSubjectId, "conversation", conversationId,
                "conversation.unblock", null));
    }

    /** Closes a conversation. CLOSED is terminal. */
    public void close(long conversationId, String actorSubjectId) {
        Conversation conversation = requireParticipant(conversationId, actorSubjectId);
        if (Conversation.CLOSED.equals(conversation.status())
                || Conversation.PURGED.equals(conversation.status())) {
            throw new IllegalStateException("conversation " + conversationId + " is already "
                    + conversation.status());
        }
        if (!conversations.moveStatus(conversationId, conversation.status(), Conversation.CLOSED,
                conversation.version())) {
            throw new OptimisticLockException("conversation " + conversationId
                    + " moved from version " + conversation.version());
        }
        audit.record(new AuditTrail.Entry(actorSubjectId, "conversation", conversationId,
                "conversation.close", null));
    }

    /** Records one participant's read position. */
    public void markRead(long conversationId, String subjectId, long sequence) {
        requireParticipant(conversationId, subjectId);
        cursors.save(new ReadCursor(conversationId, subjectId, sequence));
    }

    private Conversation requireParticipant(long conversationId, String subjectId) {
        Conversation conversation = requireConversation(conversationId);
        if (!conversation.participant(subjectId)) {
            throw new ForbiddenException(subjectId + " is not a participant of conversation "
                    + conversationId);
        }
        return conversation;
    }

    private void requireContext(String subjectId, String contextKind, long contextRef, long shopId) {
        switch (contextKind) {
            case "ORDER" -> {
                ConversationContextPort.OrderContext order = contexts.order(contextRef)
                        .orElseThrow(() -> new IllegalArgumentException(
                                "no order " + contextRef));
                if (order.shopId() != shopId) {
                    throw new IllegalArgumentException("order " + contextRef + " belongs to shop "
                            + order.shopId() + ", not " + shopId);
                }
                if (!order.buyerSubjectId().equals(subjectId)) {
                    throw new ForbiddenException(subjectId + " did not buy order " + contextRef);
                }
            }
            case "PRODUCT" -> {
                long owner = contexts.shopOfProduct(contextRef)
                        .orElseThrow(() -> new IllegalArgumentException(
                                "no product " + contextRef));
                if (owner != shopId) {
                    throw new IllegalArgumentException("product " + contextRef + " is sold by shop "
                            + owner + ", not " + shopId);
                }
            }
            case "AFTER_SALE" -> {
                ConversationContextPort.OrderContext afterSale = contexts.afterSale(contextRef)
                        .orElseThrow(() -> new IllegalArgumentException(
                                "no after-sale case " + contextRef));
                if (afterSale.shopId() != shopId) {
                    throw new IllegalArgumentException("after-sale case " + contextRef
                            + " belongs to shop " + afterSale.shopId() + ", not " + shopId);
                }
                if (!afterSale.buyerSubjectId().equals(subjectId)) {
                    throw new ForbiddenException(subjectId + " did not file after-sale case "
                            + contextRef);
                }
            }
            default -> throw new IllegalArgumentException(
                    "unknown conversation context kind: " + contextKind);
        }
    }

    private Conversation requireConversation(long conversationId) {
        return conversations.find(conversationId)
                .orElseThrow(() -> new NoSuchElementException("no conversation " + conversationId));
    }

    private static void requireSubject(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
    }
}
