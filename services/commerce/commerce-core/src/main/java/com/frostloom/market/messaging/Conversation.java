package com.frostloom.market.messaging;

import java.util.List;

/**
 * A buyer/merchant conversation, keyed by the object it is about.
 *
 * <p>{@code participants} is a snapshot written at open from the current shop
 * contact directory; it is not a permanent grant. {@code workspaceId} is a
 * billing mapping copied from an AI tenant conversation and grants nothing:
 * a subject still has to be a participant to read or send.
 */
public record Conversation(
        long id,
        String initiatorSubjectId,
        String contextKind,
        long contextRef,
        long shopId,
        String status,
        List<String> participants,
        String blockedBy,
        String workspaceId,
        long version,
        String commandKey) {

    public static final String DRAFT = "DRAFT";
    public static final String ACTIVE = "ACTIVE";
    public static final String BLOCKED = "BLOCKED";
    public static final String CLOSED = "CLOSED";
    public static final String PURGED = "PURGED";

    public Conversation {
        participants = List.copyOf(participants);
    }

    public boolean participant(String subjectId) {
        return participants.contains(subjectId);
    }

    public Conversation withId(long newId) {
        return new Conversation(newId, initiatorSubjectId, contextKind, contextRef, shopId,
                status, participants, blockedBy, workspaceId, version, commandKey);
    }

    public Conversation withStatus(String newStatus, long newVersion) {
        return new Conversation(id, initiatorSubjectId, contextKind, contextRef, shopId,
                newStatus, participants, blockedBy, workspaceId, newVersion, commandKey);
    }

    public Conversation withBlockedBy(String subjectId, long newVersion) {
        return new Conversation(id, initiatorSubjectId, contextKind, contextRef, shopId,
                BLOCKED, participants, subjectId, workspaceId, newVersion, commandKey);
    }

    /** Clears the blocker when a block is lifted; the status move is separate. */
    public Conversation withBlockerCleared(long newVersion) {
        return new Conversation(id, initiatorSubjectId, contextKind, contextRef, shopId,
                status, participants, null, workspaceId, newVersion, commandKey);
    }

    public Conversation withParticipants(List<String> newParticipants, long newVersion) {
        return new Conversation(id, initiatorSubjectId, contextKind, contextRef, shopId,
                status, newParticipants, blockedBy, workspaceId, newVersion, commandKey);
    }

    public Conversation withWorkspace(String newWorkspaceId) {
        return new Conversation(id, initiatorSubjectId, contextKind, contextRef, shopId,
                status, participants, blockedBy, newWorkspaceId, version, commandKey);
    }
}
