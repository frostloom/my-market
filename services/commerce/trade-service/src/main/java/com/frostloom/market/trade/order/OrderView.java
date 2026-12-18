package com.frostloom.market.trade.order;

import java.time.Instant;
import java.util.List;

/**
 * An order as the buyer sees it: the checkout, its lines and its status.
 *
 * <p>{@code quoteVersion} is the version a payment binds to. It is returned
 * with the order because the client that opens a payment must name exactly the
 * quote it is paying, and the order is where it reads it.
 */
public record OrderView(
        long orderId,
        String subjectId,
        long payableCents,
        long quoteVersion,
        String status,
        Instant createdAt,
        List<OrderLineView> lines,
        List<Long> merchantOrderIds,
        ShippingAddress shippingAddress) {

    public OrderView(long orderId, String subjectId, long payableCents, long quoteVersion,
            String status, Instant createdAt, List<OrderLineView> lines,
            List<Long> merchantOrderIds) {
        this(orderId, subjectId, payableCents, quoteVersion, status, createdAt, lines,
                merchantOrderIds, null);
    }

    public OrderView {
        lines = List.copyOf(lines);
        merchantOrderIds = List.copyOf(merchantOrderIds);
    }
}
