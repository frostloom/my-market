package com.frostloom.market.trade.fulfillment;

/** One durable fulfilment unit: a line of a group, with its captured snapshot. */
public record FulfillmentTask(
        long taskId,
        long groupId,
        long orderId,
        long lineId,
        String kind,
        long quantity,
        long amountCents,
        long planId,
        long tenantId,
        String state,
        int attempts,
        long version) {

    /**
     * The task with a new state, still at the version it was read at.
     *
     * <p>{@code save} is what advances the version, under a conditional update;
     * a builder that advanced it would make every write look stale to the
     * compare-and-set it is meant to satisfy.
     */
    public FulfillmentTask withState(String newState, int newAttempts) {
        return new FulfillmentTask(taskId, groupId, orderId, lineId, kind, quantity, amountCents,
                planId, tenantId, newState, newAttempts, version);
    }
}
