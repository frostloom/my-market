package com.frostloom.market.trade.fulfillment;

/** Billing's grant and reversal interface. Java never writes Billing's tables. */
public interface BillingPort {

    CreditOutcome credit(long tenantId, long amountCents, FulfillmentRef ref);

    SubscriptionOutcome activateSubscription(long tenantId, long planId, FulfillmentRef ref);

    RefundOutcome refund(long tenantId, long amountCents, String refundRef);

    /**
     * Ends a subscription's renewal without moving money.
     *
     * <p>Billing's "refund equals cancellation" rule: the period the buyer
     * already paid for is theirs to the end, {@code auto_renew} goes to 0, and
     * no cash moves. That is why this returns no amount — a subscription
     * refund is a state change, not a reversal, and the line's money is not
     * added to the refund total.
     *
     * <p>The reference is an audit anchor, not an idempotency key: Billing
     * converges on the subscription's own state, so replaying a cancellation
     * of an already-cancelled subscription is a no-op that reports
     * {@code cancelled=false}.
     */
    CancellationOutcome cancelSubscription(long tenantId, String cancelRef);

    /** {@code created=false} means the same ref was already credited. */
    record CreditOutcome(long balanceCents, boolean created) {
    }

    /** {@code activated=false} means the same ref already activated; a success. */
    record SubscriptionOutcome(boolean activated, boolean renewal) {
    }

    /** What Billing actually returned; never more than the current balance. */
    record RefundOutcome(long refundedCents) {
    }

    /** {@code cancelled=false} means there was nothing left to cancel; a success. */
    record CancellationOutcome(boolean cancelled) {
    }
}
