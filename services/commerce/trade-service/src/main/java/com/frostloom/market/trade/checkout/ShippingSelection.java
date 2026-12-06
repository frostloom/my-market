package com.frostloom.market.trade.checkout;

/** How shipping is chosen and what it costs, as the buyer selected it. */
public record ShippingSelection(String method, long feeCents) {

    public ShippingSelection {
        if (method == null || method.isBlank()) {
            throw new IllegalArgumentException("shipping method must not be blank");
        }
        if (feeCents < 0) {
            throw new IllegalArgumentException("shipping fee must not be negative");
        }
    }
}
