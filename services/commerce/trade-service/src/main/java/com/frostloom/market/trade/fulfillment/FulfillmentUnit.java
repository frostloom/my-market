package com.frostloom.market.trade.fulfillment;

import java.time.Instant;

/**
 * One fulfilment unit as an operator sees it.
 *
 * <p>{@link FulfillmentTask} is what the worker needs to execute a unit; this
 * adds the facts an operator needs to decide whether to touch it: why the last
 * attempt stopped, when the next one is due, who holds it, and the carrier's
 * reference when there is one. Reading those out of the task table is a read of
 * Trade's own authority, so no cross-schema join is involved.
 *
 * <p>{@code FAILED} is not "finished" here. The worker treats it as terminal —
 * it will not retry on its own — but for an operator it is the unit that most
 * needs a decision, which is why the default queue includes it and the retry
 * command accepts it.
 */
public record FulfillmentUnit(
        long taskId,
        long groupId,
        long orderId,
        long lineId,
        String kind,
        long quantity,
        long amountCents,
        String state,
        int attempts,
        long version,
        Instant nextRunAt,
        String leaseOwner,
        Instant leaseUntil,
        String lastError,
        String shipmentRef) {

    /**
     * Whether an operator may put this unit back in the queue.
     *
     * <p>{@code EXECUTING} is excluded on purpose: a worker holds a live lease,
     * and reopening it would race a call that may already have reached Billing.
     * A stale lease is recovered by the sweep once it expires, not by an
     * operator cutting in.
     */
    public boolean retryable() {
        return switch (state) {
            case "READY", "RESULT_UNKNOWN", "FAILED" -> true;
            default -> false;
        };
    }
}
