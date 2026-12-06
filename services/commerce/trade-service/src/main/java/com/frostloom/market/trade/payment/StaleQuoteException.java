package com.frostloom.market.trade.payment;

/** The quote the payment was started against is no longer current. */
public class StaleQuoteException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public StaleQuoteException(String message) {
        super(message);
    }
}
