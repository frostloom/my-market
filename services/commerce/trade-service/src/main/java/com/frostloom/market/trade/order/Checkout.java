package com.frostloom.market.trade.order;

import java.util.List;

/**
 * A checkout: the buyer's accepted order, split by merchant and by fulfilment
 * group, with every amount frozen.
 *
 * <p>{@code payableCents} is what the buyer pays in total. Each merchant order
 * carries its own share and each line its own allocation; both must sum to the
 * same number, which is the arithmetic the allocation tests pin down.
 */
public record Checkout(
        long checkoutId,
        long payableCents,
        List<OrderLine> lines,
        List<MerchantOrder> merchantOrders,
        List<FulfillmentGroup> fulfillmentGroups) {

    public Checkout {
        lines = List.copyOf(lines);
        merchantOrders = List.copyOf(merchantOrders);
        fulfillmentGroups = List.copyOf(fulfillmentGroups);
    }
}
