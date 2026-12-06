package com.frostloom.market.governance;

import java.util.List;

/**
 * The append-only record of platform actions.
 *
 * <p>A moderation decision that leaves no audit entry cannot be explained or
 * appealed against, so the entry is part of the transaction, not a log line
 * written afterwards.
 */
public interface AuditTrail {

    void record(Entry entry);

    List<Entry> entriesFor(String objectType, long objectId);

    /** One audit entry. {@code action} is a stable verb such as {@code review.publish}. */
    record Entry(String actorSubjectId, String objectType, long objectId, String action,
            String detail) {
    }
}
