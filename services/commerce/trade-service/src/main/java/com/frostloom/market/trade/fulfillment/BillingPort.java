package com.frostloom.market.trade.fulfillment;

/** Billing's grant and reversal interface. Java never writes Billing's tables. */
public interface BillingPort {

    CreditOutcome credit(long tenantId, long amountCents, FulfillmentRef ref);

    SubscriptionOutcome activateSubscription(long tenantId, long planId, FulfillmentRef ref);

    RefundOutcome refund(long tenantId, long amountCents, String refundRef);

    /** {@code created=false} means the same ref was already credited. */
    record CreditOutcome(long balanceCents, boolean created) {
    }

    /** {@code activated=false} means the same ref already activated; a success. */
    record SubscriptionOutcome(boolean activated, boolean renewal) {
    }

    /** What Billing actually returned; never more than the current balance. */
    record RefundOutcome(long refundedCents) {
    }
}
