package com.frostloom.market.trade.order;

import com.frostloom.market.catalog.ProductNameReader;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Reads orders from the tables the checkout wrote.
 *
 * <p>The order is the checkout; the merchant orders are its per-shop split.
 * Everything here is a read of stored snapshots, never of the catalog: the
 * buyer sees the prices they accepted, not today's. Product names are labels
 * resolved through the catalog's {@link ProductNameReader} without joining the
 * catalog table.
 */
public final class JdbcOrderReader implements OrderReader, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final ProductNameReader productNames;

    public JdbcOrderReader(DataSource dataSource, ProductNameReader productNames) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.productNames = productNames;
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own.
    }

    @Override
    public Optional<OrderView> find(long checkoutId) {
        List<Head> heads = jdbc.query(
                "SELECT id, subject_id, payable_cents, quote_version, status, created_at,"
                        + " shipping_address_id, shipping_recipient, shipping_phone,"
                        + " shipping_province, shipping_city, shipping_district,"
                        + " shipping_detail, shipping_label FROM checkout WHERE id = ?",
                (rs, rowNum) -> head(rs),
                checkoutId);
        return heads.stream().findFirst().map(head -> read(head, linesOf(List.of(head.id())),
                merchantOrdersOf(head.id())));
    }

    @Override
    public List<OrderView> listFor(String subjectId) {
        List<Head> heads = jdbc.query(
                "SELECT id, subject_id, payable_cents, quote_version, status, created_at,"
                        + " shipping_address_id, shipping_recipient, shipping_phone,"
                        + " shipping_province, shipping_city, shipping_district,"
                        + " shipping_detail, shipping_label FROM checkout WHERE subject_id = ? ORDER BY id DESC",
                (rs, rowNum) -> head(rs),
                subjectId);
        if (heads.isEmpty()) {
            return List.of();
        }
        Map<Long, List<OrderLineView>> lines = linesOf(heads.stream().map(Head::id).toList());
        List<OrderView> orders = new ArrayList<>();
        for (Head head : heads) {
            orders.add(read(head, lines, merchantOrdersOf(head.id())));
        }
        return orders;
    }

    private static OrderView read(Head head, Map<Long, List<OrderLineView>> linesById,
            List<Long> merchantOrderIds) {
        return new OrderView(head.id(), head.subjectId(), head.payableCents(), head.quoteVersion(),
                head.status(), head.createdAt(), linesById.getOrDefault(head.id(), List.of()),
                merchantOrderIds, head.shippingAddress());
    }

    private static Head head(java.sql.ResultSet rs) throws java.sql.SQLException {
        ShippingAddress address = null;
        if (rs.getObject("shipping_address_id") != null) {
            address = new ShippingAddress(rs.getLong("shipping_address_id"),
                    rs.getString("shipping_recipient"), rs.getString("shipping_phone"),
                    rs.getString("shipping_province"), rs.getString("shipping_city"),
                    rs.getString("shipping_district"), rs.getString("shipping_detail"),
                    rs.getString("shipping_label"));
        }
        return new Head(rs.getLong("id"), rs.getString("subject_id"),
                rs.getLong("payable_cents"), rs.getLong("quote_version"),
                rs.getString("status"), rs.getTimestamp("created_at").toInstant(), address);
    }

    /** The lines of several checkouts in one query, keyed by checkout. */
    private Map<Long, List<OrderLineView>> linesOf(List<Long> checkoutIds) {
        Map<Long, List<OrderLineView>> byCheckout = new LinkedHashMap<>();
        String placeholders = String.join(",", checkoutIds.stream().map(id -> "?").toList());
        List<LineRow> rows = jdbc.query(
                "SELECT l.checkout_id, l.id, l.sku_id, l.product_id, l.shop_id, l.quantity,"
                        + " l.unit_price_cents, l.allocated_cents, t.state, e.shipment_ref"
                        + " FROM order_line l"
                        + " LEFT JOIN fulfillment_task t"
                        + "   ON t.order_id = l.checkout_id AND t.line_id = l.id"
                        + " LEFT JOIN fulfillment_effect e ON e.task_id = t.id"
                        + " WHERE l.checkout_id IN (" + placeholders + ") ORDER BY l.id",
                (rs, rowNum) -> new LineRow(rs.getLong("checkout_id"), rs.getLong("id"),
                        rs.getLong("sku_id"), rs.getLong("product_id"), rs.getLong("shop_id"),
                        rs.getLong("quantity"), rs.getLong("unit_price_cents"),
                        rs.getLong("allocated_cents"), rs.getString("state"),
                        rs.getString("shipment_ref")),
                checkoutIds.toArray());
        Map<Long, String> names = productNames.namesOf(
                rows.stream().map(LineRow::productId).toList());
        for (LineRow row : rows) {
            String name = names.getOrDefault(row.productId(), "");
            byCheckout.computeIfAbsent(row.checkoutId(), k -> new ArrayList<>())
                    .add(new OrderLineView(row.id(), row.skuId(), row.productId(), row.shopId(),
                            row.quantity(), row.unitPriceCents(), row.allocatedCents(),
                            row.state(), name, row.trackingRef()));
        }
        return byCheckout;
    }

    private List<Long> merchantOrdersOf(long checkoutId) {
        return jdbc.query("SELECT id FROM merchant_order WHERE checkout_id = ? ORDER BY id",
                (rs, rowNum) -> rs.getLong(1), checkoutId);
    }

    private record Head(long id, String subjectId, long payableCents, long quoteVersion,
            String status, java.time.Instant createdAt, ShippingAddress shippingAddress) {
    }

    private record LineRow(long checkoutId, long id, long skuId, long productId, long shopId,
            long quantity, long unitPriceCents, long allocatedCents, String state,
            String trackingRef) {
    }
}
