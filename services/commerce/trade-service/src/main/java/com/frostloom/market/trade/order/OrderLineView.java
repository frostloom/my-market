package com.frostloom.market.trade.order;

/**
 * One line of an order as a buyer reads it.
 *
 * <p>It carries the immutable snapshot: the price the line was sold at and its
 * share of the payable amount. A view that re-read the catalog would show a
 * price the buyer never agreed to.
 *
 * <p>{@code fulfilmentState} is the line's unit, not the order's: an order can
 * hold one shipped parcel and one subscription. It is what the page draws the
 * "confirm receipt" and "write a review" actions from — both are refused by the
 * server for a line that has not arrived, and a page that offered them anyway
 * would be inviting a click that fails. A line with no task yet (an unpaid
 * checkout) reports {@code null}, which is a different answer from "not
 * delivered" and reads that way.
 */
public record OrderLineView(
        long lineId,
        long skuId,
        long productId,
        long shopId,
        long quantity,
        long unitPriceCents,
        long allocatedCents,
        String fulfilmentState) {
}
