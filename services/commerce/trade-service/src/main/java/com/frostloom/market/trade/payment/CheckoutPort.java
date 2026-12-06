package com.frostloom.market.trade.payment;

/** Reads the checkout a payment is against and records its terminal state. */
public interface CheckoutPort {

    long quoteVersion(long checkoutId);

    long payableCents(long checkoutId);

    String checkoutStatus(long checkoutId);

    void markPaid(long checkoutId);

    void markClosed(long checkoutId);
}
