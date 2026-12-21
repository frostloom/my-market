package com.frostloom.market.trade.order;

/**
 * One line of an order as a buyer reads it.
 *
 * <p>It carries the immutable snapshot: the price the line was sold at and its
 * share of the payable amount. A view that re-read the catalog would show a
 * price the buyer never agreed to.
 *
 * <p>{@code productName} is the one field read live: the buyer's order page has
 * to say what was bought, and "SKU 11" is not an answer. The name is not a
 * price — a merchant renaming a product does not change what the buyer agreed
 * to pay — so reading it now is safe where reading the price would not be. A
 * product deleted after the sale still answers its name from the row, and an
 * id with no product row answers an empty name rather than failing the order.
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
        String fulfilmentState,
        String productName,
        String trackingRef) {

    public OrderLineView {
        trackingRef = trackingRef == null ? "" : trackingRef;
    }

    /** A line whose product row is gone: the id still identifies what was sold. */
    public OrderLineView(long lineId, long skuId, long productId, long shopId, long quantity,
            long unitPriceCents, long allocatedCents, String fulfilmentState) {
        this(lineId, skuId, productId, shopId, quantity, unitPriceCents, allocatedCents,
                fulfilmentState, "", "");
    }

    public OrderLineView(long lineId, long skuId, long productId, long shopId, long quantity,
            long unitPriceCents, long allocatedCents, String fulfilmentState, String productName) {
        this(lineId, skuId, productId, shopId, quantity, unitPriceCents, allocatedCents,
                fulfilmentState, productName, "");
    }
}
