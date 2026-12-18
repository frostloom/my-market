package com.frostloom.market.trade.order;

import java.util.List;

/**
 * A checkout: the buyer's accepted order, split by merchant and by fulfilment
 * group, with every amount frozen.
 *
 * <p>{@code quoteVersion} is the version a payment binds to: it is the cart
 * version the buyer confirmed, and an attempt that names a different one is
 * refused rather than settled at a price the checkout has since replaced.
 *
 * <p>{@code status} is the stored status, not a constant. A confirm writes
 * {@code PENDING_PAYMENT}, but a retried confirm returns the checkout it
 * already made — which may have been paid or closed since — and a response
 * that said {@code PENDING_PAYMENT} would tell the buyer to pay an order that
 * is already settled.
 *
 * <p>{@code payableCents} is what the buyer pays in total, already net of
 * {@code discountCents}. Each merchant order carries its own share and each
 * line its own allocation; both must sum to the same number, which is the
 * arithmetic the allocation tests pin down.
 */
public record Checkout(
        long checkoutId,
        long payableCents,
        long discountCents,
        long quoteVersion,
        String status,
        List<OrderLine> lines,
        List<MerchantOrder> merchantOrders,
        List<FulfillmentGroup> fulfillmentGroups,
        ShippingAddress shippingAddress) {

    public Checkout(long checkoutId, long payableCents, long discountCents, long quoteVersion,
            String status, List<OrderLine> lines, List<MerchantOrder> merchantOrders,
            List<FulfillmentGroup> fulfillmentGroups) {
        this(checkoutId, payableCents, discountCents, quoteVersion, status, lines, merchantOrders,
                fulfillmentGroups, null);
    }

    public Checkout {
        if (status == null || status.isBlank()) {
            throw new IllegalArgumentException("a checkout has a status");
        }
        if (discountCents < 0) {
            throw new IllegalArgumentException("a discount cannot be negative");
        }
        lines = List.copyOf(lines);
        merchantOrders = List.copyOf(merchantOrders);
        fulfillmentGroups = List.copyOf(fulfillmentGroups);
    }
}
