package com.frostloom.market.trade.fulfillment;

/**
 * What Trade intended to do for one unit, frozen before the external call.
 *
 * <p>Every attempt reads this, never the mutable task row. An operator who
 * edits a task's amount or kind must not change what a replay grants: the
 * reference Billing already keyed on was derived from these values, so a
 * changed amount would be a second grant under a name that no longer matches
 * what was recorded.
 */
public record FulfillmentCapture(
        String kind,
        String ref,
        long amountCents,
        long planId,
        long tenantId) {

    /** The canonical reference, rebuilt from the captured bytes. */
    public FulfillmentRef reference(long orderId, long lineId) {
        return new FulfillmentRef(kind, orderId, lineId);
    }
}
