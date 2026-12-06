package com.frostloom.market.catalog;

/**
 * An amount in the smallest currency unit.
 *
 * <p>The first release is RMB only and has no tax or commission, so a plain
 * integer of fen is enough and floating point is exactly what must not be used
 * to represent money that has to sum to a payable total.
 */
public record Money(long cents) {

    public Money {
        if (cents < 0) {
            throw new IllegalArgumentException("amount must not be negative");
        }
    }
}
