package com.frostloom.market.messaging;

import java.util.List;
import java.util.Optional;

/**
 * Persistence port for conversations.
 *
 * <p>The two compound moves are single conditional writes: opening writes the
 * participant snapshot in the same statement that flips the status, and
 * blocking writes the blocker in the same statement. Splitting them would let a
 * concurrent reader see ACTIVE with a stale participant list.
 */
public interface ConversationRepository {

    Optional<Long> findDraftKey(String subjectId, String contextKind, long contextRef,
            String idemKey);

    /** Inserts the draft; a duplicate command key returns the existing conversation's id. */
    long insert(Conversation conversation);

    Optional<Conversation> find(long conversationId);

    /** DRAFT → ACTIVE with the participant snapshot, conditional on the version. */
    boolean open(long conversationId, List<String> participants, long expectedVersion);

    boolean moveStatus(long conversationId, String from, String to, long expectedVersion);

    /** ACTIVE → BLOCKED with the participant who blocked, conditional on the version. */
    boolean block(long conversationId, String blockedBy, long expectedVersion);
}
