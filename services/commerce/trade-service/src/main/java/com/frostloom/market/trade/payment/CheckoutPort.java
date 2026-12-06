package com.frostloom.market.trade.payment;

/** Reads the checkout a payment is against and records its terminal state. */
public interface CheckoutPort {

    /** The buyer the checkout belongs to; a payment must be opened by them. */
    String ownerSubjectId(long checkoutId);

    long quoteVersion(long checkoutId);

    long payableCents(long checkoutId);

    String checkoutStatus(long checkoutId);

    void markPaid(long checkoutId);

    void markClosed(long checkoutId);

    /**
     * Schedules the paid checkout's fulfilment tasks, in this transaction.
     *
     * <p>A payment that commits has its tasks; a payment that rolls back has
     * none. Scheduling outside the settlement would let a crash between the two
     * charge a buyer for an order nothing will ever ship.
     */
    void scheduleFulfillment(long checkoutId);
}
