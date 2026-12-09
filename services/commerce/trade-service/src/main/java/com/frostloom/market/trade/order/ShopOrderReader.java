package com.frostloom.market.trade.order;

import java.util.List;
import java.util.Optional;

/**
 * Reads orders for the shop that sold them.
 *
 * <p>The buyer's reader answers "my orders"; this one answers "my shop's
 * orders", which is a different question with a different guard. A merchant
 * acts on the lines they sell — ship them, refund them, answer for them — and
 * the platform's order id is not a shop's id: one checkout can split across
 * several shops, and a shop must see only its own lines.
 */
public interface ShopOrderReader {

    /**
     * One line of a shop's order, as the merchant reads it.
     *
     * <p>{@code version} is the fulfilment unit's version, which the hand-over
     * command must send: it is what makes two merchants on one row lose
     * instead of both marking the same parcel shipped. Zero when the line has
     * no unit yet (an unpaid checkout).
     */
    record ShopLine(
            long lineId,
            long productId,
            String productName,
            long quantity,
            long unitPriceCents,
            long allocatedCents,
            String fulfilmentState,
            long version) {
    }

    /** One checkout as it concerns one shop: the shop's lines, not the buyer's total. */
    record ShopOrder(
            long orderId,
            long shopId,
            String status,
            String createdAt,
            List<ShopLine> lines) {
        public ShopOrder {
            lines = List.copyOf(lines);
        }
    }

    /** The shop's orders, newest first. */
    List<ShopOrder> forShop(long shopId);

    /**
     * One of the shop's orders, or empty when it does not exist or holds none
     * of the shop's lines.
     *
     * <p>Empty for both is deliberate: to this shop, an order that is not
     * theirs does not exist, and answering 403 would only confirm the id.
     */
    Optional<ShopOrder> findForShop(long shopId, long orderId);
}
