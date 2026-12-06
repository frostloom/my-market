package com.frostloom.market.trade.fulfillment;

/** The external call's outcome is unknown: it may or may not have committed. */
public class ExternalOutcomeUnknownException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public ExternalOutcomeUnknownException(String message) {
        super(message);
    }
}
