package com.frostloom.market.trade.aftersale;

/**
 * The refund channel answered, and the answer was no.
 *
 * <p>Deliberately not an unknown outcome: a refusal will not succeed on retry,
 * and the request keeps its budget rather than releasing it.
 */
public class ChannelRefusalException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public ChannelRefusalException(String message) {
        super(message);
    }
}
