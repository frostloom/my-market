package com.frostloom.market.trade.fulfillment;

/**
 * Billing answered, and the answer was no.
 *
 * <p>This is deliberately not an unknown outcome. A refused grant will not
 * succeed on retry, so retrying it forever would hide a real error behind an
 * infinite loop; the worker must surface it instead.
 */
public class BillingRefusalException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public BillingRefusalException(String message, Throwable cause) {
        super(message, cause);
    }
}
