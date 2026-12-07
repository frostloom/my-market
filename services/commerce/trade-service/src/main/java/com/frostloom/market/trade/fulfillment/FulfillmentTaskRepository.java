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

    /**
     * The full captured payload: the authority for every attempt after the
     * first. A retry must grant the amount that was recorded, not the amount
     * the mutable task row happens to hold now.
     */
    Optional<FulfillmentCapture> capture(long taskId);

    /** Freezes the intent before the external call; a second call is a no-op. */
    void capture(long taskId, String kind);

    void save(FulfillmentTask task);

    void recordDelivered(long taskId, long amountCents);

    /**
     * Marks the unit delivered and records its effect as one write.
     *
     * <p>A terminal state with no effect, or an effect on a unit that never
     * advanced, are both wrong; a worker never revisits a terminal unit, so the
     * first would be permanent. Implementations that can share a transaction
     * must; the default keeps the two calls for an in-memory store.
     */
    default void completeDelivered(long taskId, long expectedVersion, long deliveredCents) {
        throw new UnsupportedOperationException("this store cannot complete atomically");
    }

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
     * Claims one unit for a worker, if it is open and nobody holds it.
     *
     * <p>The claim is a conditional update: two workers that both read the same
     * open row must not both run its external call. A lease that has expired is
     * claimable again, because a crashed worker must not strand the unit.
     *
     * @return whether this worker now holds the unit
     */
    boolean claim(long taskId, String worker, java.time.Instant now, java.time.Instant leaseUntil);

    /**
     * Puts an unfinished unit back with a due time and the reason it stopped.
     *
     * <p>Used for an unknown external outcome: the reference stays the same, so
     * the retry converges on whatever the first attempt actually did.
     */
    void reschedule(long taskId, String worker, String reason, java.time.Instant now,
            java.time.Instant nextRunAt);

    /**
     * Releases a unit that certainly did not happen, leaving it READY.
     *
     * <p>A missing carrier is not an unknown outcome: nothing was handed over,
     * so the unit must be retried once a carrier exists rather than marked
     * shipped or put on the unknown-outcome backoff. The due time still
     * applies, so a sweep does not spin on it.
     */
    void release(long taskId, String worker, String reason, java.time.Instant now,
            java.time.Instant nextRunAt);

    /** Records a terminal failure; the unit is not retried. */
    void fail(long taskId, String worker, String reason, java.time.Instant now);

    /**
     * Open units that are due, soonest first.
     *
     * <p>This is the sweep's query. It is what makes a lost wake-up recoverable:
     * the message only shortens the wait, the row decides. It also returns a
     * unit whose worker died mid-call, once its lease has expired, because that
     * is the only way such a unit ever comes back.
     */
    java.util.List<FulfillmentTask> due(java.time.Instant now, int limit);

    /**
     * Creates the task for one order line, idempotent on the line.
     *
     * <p>A re-applied payment must not create a second task: a second task is a
     * second grant.
     */
    void schedule(long groupId, long orderId, long lineId, String kind, long quantity,
            long amountCents, long planId, long tenantId);

    /** Records the carrier's tracking reference for a shipped unit. */
    void recordShipment(long taskId, String trackingRef);

    /**
     * Marks the unit SHIPPED and records the carrier's reference as one write.
     *
     * <p>Same reasoning as {@link #completeDelivered}: a reference on a task
     * that never reached SHIPPED, or a SHIPPED task with no reference, is a
     * shipment nobody can trace — and the retry would hand the parcel to the
     * carrier a second time.
     */
    default void completeShipped(long taskId, long expectedVersion, String trackingRef) {
        throw new UnsupportedOperationException("this store cannot ship atomically");
    }
}
