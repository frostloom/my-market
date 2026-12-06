package com.frostloom.market.governance;

/**
 * A report against a review or a message.
 *
 * <p>The state machine is submitted → in_review → actioned/rejected →
 * appealed → closed. {@code evidenceRef} is fixed at submit; {@code status}
 * moves only through conditional updates.
 */
public record Report(
        long id,
        String reporterSubjectId,
        String targetType,
        long targetId,
        long shopId,
        String reason,
        String evidenceRef,
        String status,
        String commandKey) {

    public static final String SUBMITTED = "submitted";
    public static final String IN_REVIEW = "in_review";
    public static final String ACTIONED = "actioned";
    public static final String REJECTED = "rejected";
    public static final String APPEALED = "appealed";
    public static final String CLOSED = "closed";

    public Report withId(long newId) {
        return new Report(newId, reporterSubjectId, targetType, targetId, shopId, reason,
                evidenceRef, status, commandKey);
    }

    public Report withStatus(String newStatus) {
        return new Report(id, reporterSubjectId, targetType, targetId, shopId, reason,
                evidenceRef, newStatus, commandKey);
    }
}
