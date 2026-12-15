package com.frostloom.market.trade.payment;

/**
 * The payment provider answered, and the answer was no.
 *
 * <p>Deliberately not an unknown outcome: a refusal did not create a payment
 * at the provider, and the attempt keeps its state for an explicit retry under
 * the same reference.
 */
public class PaymentChannelRefusalException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public PaymentChannelRefusalException(String message) {
        super(message);
    }
}
