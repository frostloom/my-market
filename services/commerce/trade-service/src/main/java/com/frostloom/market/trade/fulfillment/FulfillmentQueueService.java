package com.frostloom.market.trade.fulfillment;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import java.time.Clock;
import java.util.List;
import java.util.NoSuchElementException;

/**
 * The platform's fulfilment queue.
 *
 * <p>The worker retries a unit on its own until its attempts run out; after that
 * the unit is FAILED and nothing will look at it again. Without this queue that
 * is invisible: an AI grant that never reached Billing and a parcel whose
 * carrier refused both sit in the table with no reader. This is the reader, and
 * the one command that gives such a unit another try.
 *
 * <p>Reading and reviving are platform operations, gated on the
 * {@code platform-operator} role and audited. A merchant must not be able to
 * re-run a grant for their own order: the retry is a second attempt at moving
 * money or goods, and it is the platform's call, not the seller's.
 */
public final class FulfillmentQueueService {

    private final FulfillmentQueueRepository queue;
    private final AuditTrail audit;
    private final Clock clock;

    public FulfillmentQueueService(FulfillmentQueueRepository queue, AuditTrail audit, Clock clock) {
        this.queue = queue;
        this.audit = audit;
        this.clock = clock;
    }

    /**
     * The operator's backlog.
     *
     * <p>{@code state} narrows to one state; without one the queue is every
     * unresolved unit. An unknown state is a bad argument, not an empty list:
     * a typo that silently answered "nothing waiting" would hide the backlog.
     */
    public List<FulfillmentUnit> backlog(Actor actor, String state, int limit) {
        requireOperator(actor);
        if (state != null && !state.isBlank() && !known(state)) {
            throw new IllegalArgumentException("unknown fulfilment state: " + state);
        }
        return queue.queue(state == null || state.isBlank() ? null : state, clamp(limit));
    }

    /** One unit, for the row an operator is looking at. */
    public FulfillmentUnit unit(Actor actor, long taskId) {
        requireOperator(actor);
        return queue.find(taskId)
                .orElseThrow(() -> new NoSuchElementException("no fulfilment task " + taskId));
    }

    /**
     * Puts a unit back in the queue at the version the operator read.
     *
     * <p>The audit entry is written before the row moves, and it names the
     * version that was revived: a retry that later grants twice can be traced
     * to the operator who asked for it. The command is refused when the unit is
     * already resolved or already running — those are not "nothing happened",
     * they are a screen that must be re-read.
     */
    public FulfillmentUnit retry(Actor actor, long taskId, long expectedVersion) {
        requireOperator(actor);
        FulfillmentUnit unit = queue.find(taskId)
                .orElseThrow(() -> new NoSuchElementException("no fulfilment task " + taskId));
        if (unit.version() != expectedVersion) {
            throw new OptimisticLockException("fulfilment task " + taskId + " is at version "
                    + unit.version() + ", operator saw " + expectedVersion);
        }
        if (!unit.retryable()) {
            throw new IllegalStateException("fulfilment task " + taskId + " is " + unit.state()
                    + "; only a READY, RESULT_UNKNOWN or FAILED unit can be retried");
        }
        audit.record(new AuditTrail.Entry(actor.subjectId(), "fulfillment", taskId,
                "fulfillment.retry", "state=" + unit.state() + " attempts=" + unit.attempts()
                        + " version=" + expectedVersion));
        if (!queue.reopen(taskId, expectedVersion, clock.instant())) {
            // The audit entry is already written, but the row did not move: a
            // second operator or the worker got there first. The refusal is
            // still honest — the retry this caller asked for did not happen.
            throw new OptimisticLockException("fulfilment task " + taskId
                    + " moved before it could be reopened");
        }
        return queue.find(taskId)
                .orElseThrow(() -> new NoSuchElementException("no fulfilment task " + taskId));
    }

    private static void requireOperator(Actor actor) {
        if (!actor.platformOperator()) {
            throw new ForbiddenException(actor.subjectId()
                    + " is not a platform operator; the fulfilment queue is the platform's");
        }
    }

    /** The states a unit can hold, from the schema's comment. */
    private static boolean known(String state) {
        return switch (state) {
            case "READY", "EXECUTING", "RESULT_UNKNOWN", "SHIPPED", "DELIVERED", "CANCELLED",
                    "FAILED" -> true;
            default -> false;
        };
    }

    /** A page of the queue is bounded; an operator does not need every row at once. */
    private static int clamp(int limit) {
        if (limit <= 0) {
            return 100;
        }
        return Math.min(limit, 500);
    }
}
