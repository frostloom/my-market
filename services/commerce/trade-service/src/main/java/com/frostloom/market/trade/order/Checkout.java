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
 * <p>{@code payableCents} is what the buyer pays in total. Each merchant order
 * carries its own share and each line its own allocation; both must sum to the
 * same number, which is the arithmetic the allocation tests pin down.
 */
public record Checkout(
        long checkoutId,
        long payableCents,
        long quoteVersion,
        List<OrderLine> lines,
        List<MerchantOrder> merchantOrders,
        List<FulfillmentGroup> fulfillmentGroups) {

    public Checkout {
        lines = List.copyOf(lines);
        merchantOrders = List.copyOf(merchantOrders);
        fulfillmentGroups = List.copyOf(fulfillmentGroups);
    }
}
