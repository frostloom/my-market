package com.frostloom.market.trade.order;

/**
 * One line of an order as a buyer reads it.
 *
 * <p>It carries the immutable snapshot: the price the line was sold at and its
 * share of the payable amount. A view that re-read the catalog would show a
 * price the buyer never agreed to.
 */
public record OrderLineView(
        long lineId,
        long skuId,
        long productId,
        long shopId,
        long quantity,
        long unitPriceCents,
        long allocatedCents) {
}
