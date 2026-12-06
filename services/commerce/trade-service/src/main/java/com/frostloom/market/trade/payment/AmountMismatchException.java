package com.frostloom.market.trade.payment;

/** The callback's amount does not match what the buyer owes. */
public class AmountMismatchException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public AmountMismatchException(String message) {
        super(message);
    }
}
