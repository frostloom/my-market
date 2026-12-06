package com.frostloom.market.trade.payment;

/**
 * A worker holds a lease that a newer worker has superseded.
 *
 * <p>Two workers can wake for the same deadline after a crash. The generation
 * is what makes only the current lease holder act; the superseded one is
 * refused rather than racing the live worker to close the order.
 */
public class StaleLeaseException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public StaleLeaseException(String message) {
        super(message);
    }
}
