package com.frostloom.market.trade.order;

import com.frostloom.market.catalog.ProductNameReader;
import java.sql.Timestamp;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Builds the buyer-visible trajectory from checkout, payment, fulfilment and
 * delivery rows. The query only reads facts Trade already stored; nothing here
 * calls a carrier or invents an event that has not happened.
 */
public final class JdbcOrderTrackingReader implements OrderTrackingReader {

    private final JdbcTemplate jdbc;
    private final ProductNameReader productNames;

    public JdbcOrderTrackingReader(DataSource dataSource, ProductNameReader productNames) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.productNames = productNames;
    }

    @Override
    public Optional<OrderTrackingView> read(long checkoutId) {
        List<Row> rows = jdbc.query(
                "SELECT c.id, c.status, c.created_at, c.id AS checkout_id,"
                        + " l.id AS line_id, l.product_id, l.shop_id, l.quantity,"
                        + " t.state AS task_state, t.created_at AS task_created,"
                        + " t.updated_at AS task_updated, e.shipment_ref,"
                        + " d.carrier_ref, d.created_at AS delivery_created,"
                        + " p.status AS payment_status, p.created_at AS payment_created,"
                        + " p.updated_at AS payment_updated"
                        + " FROM checkout c"
                        + " JOIN order_line l ON l.checkout_id = c.id"
                        + " LEFT JOIN fulfillment_task t"
                        + "   ON t.order_id = c.id AND t.line_id = l.id"
                        + " LEFT JOIN fulfillment_effect e ON e.task_id = t.id"
                        + " LEFT JOIN delivery d ON d.order_id = c.id AND d.line_id = l.id"
                        + " LEFT JOIN payment_attempt p ON p.id ="
                        + "   (SELECT MAX(p2.id) FROM payment_attempt p2 WHERE p2.checkout_id = c.id)"
                        + " WHERE c.id = ? ORDER BY l.id",
                (rs, rowNum) -> new Row(
                        rs.getLong("id"), rs.getString("status"), instant(rs.getTimestamp("created_at")),
                        rs.getLong("line_id"), rs.getLong("product_id"), rs.getLong("shop_id"),
                        rs.getLong("quantity"), rs.getString("task_state"),
                        instant(rs.getTimestamp("task_created")),
                        instant(rs.getTimestamp("task_updated")),
                        rs.getString("shipment_ref"), rs.getString("carrier_ref"),
                        instant(rs.getTimestamp("delivery_created")),
                        rs.getString("payment_status"),
                        instant(rs.getTimestamp("payment_created")),
                        instant(rs.getTimestamp("payment_updated"))),
                checkoutId);
        if (rows.isEmpty()) {
            return Optional.empty();
        }
        Map<Long, String> names = productNames.namesOf(rows.stream().map(Row::productId).toList());
        List<OrderTrackingView.LineTracking> lines = rows.stream().map(row ->
                new OrderTrackingView.LineTracking(row.lineId(), row.productId(), row.shopId(),
                        names.getOrDefault(row.productId(), ""), row.quantity(),
                        row.taskState(), trackingRef(row), events(row))).toList();
        Row first = rows.get(0);
        return Optional.of(new OrderTrackingView(first.checkoutId(), first.checkoutStatus(),
                first.checkoutCreatedAt(), lines));
    }

    private static String trackingRef(Row row) {
        if (row.carrierRef() != null && !row.carrierRef().isBlank()) {
            return row.carrierRef();
        }
        return row.shipmentRef() == null ? "" : row.shipmentRef();
    }

    private static List<OrderTrackingView.Event> events(Row row) {
        List<OrderTrackingView.Event> events = new ArrayList<>();
        add(events, "ORDER_CREATED", row.checkoutCreatedAt(), "");
        if (row.paymentStatus() != null) {
            String stage = switch (row.paymentStatus()) {
                case "SUCCEEDED" -> "PAYMENT_SUCCEEDED";
                case "FAILED", "CANCELLED" -> "PAYMENT_FAILED";
                default -> "PAYMENT_PENDING";
            };
            add(events, stage, firstNonNull(row.paymentUpdated(), row.paymentCreated()), "");
        }
        String state = row.taskState();
        if (state != null) {
            Instant taskAt = firstNonNull(row.taskUpdated(), row.taskCreated());
            boolean dispatched = row.shipmentRef() != null && !row.shipmentRef().isBlank()
                    || "SHIPPED".equals(state) || "DELIVERED".equals(state);
            if (dispatched) {
                add(events, "SHIPMENT_DISPATCHED", taskAt, trackingRef(row));
            } else {
                String stage = switch (state) {
                    case "READY" -> "FULFILLMENT_READY";
                    case "EXECUTING" -> "FULFILLMENT_EXECUTING";
                    case "RESULT_UNKNOWN" -> "FULFILLMENT_UNKNOWN";
                    case "FAILED" -> "FULFILLMENT_FAILED";
                    case "CANCELLED" -> "FULFILLMENT_CANCELLED";
                    default -> null;
                };
                if (stage != null) {
                    add(events, stage, taskAt, "");
                }
            }
            if (row.deliveryCreatedAt() != null || "DELIVERED".equals(state)) {
                Instant deliveredAt = firstNonNull(row.deliveryCreatedAt(), taskAt);
                add(events, "DELIVERY_CONFIRMED", deliveredAt, trackingRef(row));
            }
        }
        events.sort(Comparator.comparing(OrderTrackingView.Event::occurredAt,
                Comparator.nullsLast(Comparator.naturalOrder())));
        return events;
    }

    private static void add(List<OrderTrackingView.Event> events, String stage, Instant at,
            String detail) {
        events.add(new OrderTrackingView.Event(stage, at, detail == null ? "" : detail));
    }

    private static Instant firstNonNull(Instant first, Instant second) {
        return first != null ? first : second;
    }

    private static Instant instant(Timestamp timestamp) {
        return timestamp == null ? null : timestamp.toInstant();
    }

    private record Row(long checkoutId, String checkoutStatus, Instant checkoutCreatedAt,
            long lineId, long productId, long shopId, long quantity, String taskState,
            Instant taskCreated, Instant taskUpdated, String shipmentRef, String carrierRef,
            Instant deliveryCreatedAt, String paymentStatus, Instant paymentCreated,
            Instant paymentUpdated) {
    }
}
