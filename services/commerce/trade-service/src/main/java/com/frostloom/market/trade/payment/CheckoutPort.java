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

    /**
     * Turns the checkout's stock holds into sales, in this transaction.
     *
     * <p>A settled payment is a sale: the units move from reserved to sold, or
     * they stay reserved forever and the SKU slowly stops being sellable. It
     * commits with the settlement for the same reason the fulfilment tasks do.
     */
    void commitStock(long checkoutId);

    /**
     * Returns the checkout's stock holds to available, in this transaction.
     *
     * <p>An order that closes unpaid never sold anything; leaving its hold in
     * place is a sale that did not happen.
     */
    void releaseStock(long checkoutId);

    /**
     * The buyer's confirm command, which is also the coupon lock's operation id.
     *
     * <p>Settlement and the deadline both need it to commit or release the
     * checkout's coupons under the same operation the lock was taken under. It
     * is the checkout's own idem key, read from the row — never re-derived from
     * the payment or the callback, which would name a different operation and
     * match no lock.
     */
    String confirmOperation(long checkoutId);
}
