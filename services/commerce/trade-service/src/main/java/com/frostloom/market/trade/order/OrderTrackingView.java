package com.frostloom.market.trade.order;

import java.time.Instant;
import java.util.List;

/**
 * An order's logistics trajectory as its buyer sees it.
 *
 * <p>Every line carries its own events because an order can mix physical goods
 * and AI entitlements; a line with a waybill reports dispatch and delivery,
 * while an entitlement reports its fulfilment state.
 */
public record OrderTrackingView(
        long orderId,
        String orderStatus,
        Instant orderCreatedAt,
        List<LineTracking> lines) {

    public OrderTrackingView {
        lines = List.copyOf(lines);
    }

    /** One line's fulfilment state and event timeline. */
    public record LineTracking(
            long lineId,
            long productId,
            long shopId,
            String productName,
            long quantity,
            String fulfilmentState,
            String trackingRef,
            List<Event> events) {

        public LineTracking {
            trackingRef = trackingRef == null ? "" : trackingRef;
            events = List.copyOf(events);
        }
    }

    /** One timestamped step on the line's trajectory. */
    public record Event(String stage, Instant occurredAt, String detail) {
    }
}
