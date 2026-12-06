package com.frostloom.market.trade.fulfillment;

import java.util.Optional;

/**
 * Persistence for fulfilment tasks and their captured execution payload.
 *
 * <p>Two writes are deliberately separate. The capture happens before the
 * external call and is never overwritten: it is the record of what Trade
 * intended to do, so a later edit to the mutable task row cannot change what is
 * replayed. The state transition happens after, and only from the state the
 * executor expects to find.
 */
public interface FulfillmentTaskRepository {

    Optional<FulfillmentTask> find(long taskId);

    /** The kind captured on first execution; never overwritten. */
    Optional<String> capturedKind(long taskId);

    void capture(long taskId, String kind);

    void save(FulfillmentTask task);

    void recordDelivered(long taskId, long amountCents);

    void recordReversed(long taskId, long refundedCents);

    /**
     * Units of the same group that are still open, not counting this task.
     *
     * <p>A group completes only when every one of its units has a terminal
     * result; a single line confirming is not the group finishing.
     */
    int openUnitsInGroup(long groupId, long exceptTaskId);

    /** Marks the group complete; every unit already has a terminal result. */
    void closeGroup(long groupId);

    /**
     * Creates the task for one order line, idempotent on the line.
     *
     * <p>A re-applied payment must not create a second task: a second task is a
     * second grant.
     */
    void schedule(long groupId, long orderId, long lineId, String kind, long quantity,
            long amountCents, long planId, long tenantId);
}
