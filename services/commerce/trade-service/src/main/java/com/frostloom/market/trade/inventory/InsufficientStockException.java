package com.frostloom.market.trade.inventory;

/** There is not enough stock in the bucket the operation draws from. */
public class InsufficientStockException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public InsufficientStockException(String message) {
        super(message);
    }
}
