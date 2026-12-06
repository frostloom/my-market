package com.frostloom.market.trade.payment;

/**
 * A payment command named a checkout that is not the caller's.
 *
 * <p>Distinct from a stale quote: the quote may be current and the amount may
 * match, but the checkout belongs to another buyer, and the request is refused
 * before any attempt is opened.
 */
public final class ForbiddenCheckoutException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public ForbiddenCheckoutException(String message) {
        super(message);
    }
}
