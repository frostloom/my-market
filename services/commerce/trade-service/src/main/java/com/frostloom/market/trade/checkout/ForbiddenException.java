package com.frostloom.market.trade.checkout;

/** The caller is authenticated but not allowed to act on this resource. */
public class ForbiddenException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public ForbiddenException(String message) {
        super(message);
    }
}
