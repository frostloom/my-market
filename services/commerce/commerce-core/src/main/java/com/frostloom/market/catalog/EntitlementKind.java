package com.frostloom.market.catalog;

/**
 * What kind of entitlement a product grants, if any.
 *
 * <p>Trade splits a checkout into fulfilment groups by this, not by whether a
 * plan reference is present: a monthly card and a one-off credit both name a
 * Billing plan, but one is activated and the other is credited. Without the
 * distinction a subscription would be delivered as a single credit.
 */
public enum EntitlementKind {

    /** A physical product; fulfilment ships it. */
    NONE,

    /** A one-off AI balance top-up; fulfilment credits the tenant. */
    CREDIT,

    /** A recurring plan; fulfilment activates the subscription. */
    SUBSCRIPTION
}
