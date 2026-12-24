package com.frostloom.market.trade.review;

import com.frostloom.market.review.PurchasedLine;
import com.frostloom.market.review.PurchasedLinePort;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Reads the purchase fact a review's entitlement is keyed by.
 *
 * <p>Trade owns these tables, so this is a read of its own authority, not a
 * cross-authority join. It answers three questions for one line: who bought it
 * (the checkout's subject), which shop sold it, and whether it has been
 * delivered.
 *
 * <p><b>Delivered.</b> Trade has two terminal vocabularies. An AI credit or a
 * subscription is {@code DELIVERED} when its effect commits; a physical parcel
 * is {@code SHIPPED} when the carrier accepts it and {@code DELIVERED} once the
 * buyer confirms receipt (see {@link JdbcDeliveryStore}). Both terminal states
 * count, and the {@code delivery} row is the authoritative record for a physical
 * line — the task's state alone was never enough, because nothing wrote
 * {@code DELIVERED} for a physical unit before the confirm command existed.
 *
 * <p><b>Refunded units.</b> The after-sale budget's {@code refunded_units} is
 * the count the badge is withdrawn by. A line with no budget row has refunded
 * nothing, which is the honest default rather than a missing fact.
 */
public final class JdbcPurchasedLinePort implements PurchasedLinePort {

    private final JdbcTemplate jdbc;

    public JdbcPurchasedLinePort(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public Optional<PurchasedLine> findLine(long orderId, long lineId) {
        List<PurchasedLine> rows = jdbc.query(
                "SELECT c.subject_id, l.shop_id, l.quantity,"
                        + " COALESCE(b.refunded_units, 0) AS refunded_units,"
                        + " l.merchant_order_id, l.product_id,"
                        + " (SELECT COUNT(*) FROM order_line l2"
                        + "   WHERE l2.merchant_order_id = l.merchant_order_id"
                        + "     AND l2.id <= l.id) AS line_no,"
                        + " (EXISTS (SELECT 1 FROM fulfillment_task t"
                        + "    WHERE t.order_id = l.checkout_id AND t.line_id = l.id"
                        + "      AND t.state = 'DELIVERED')"
                        + "  OR EXISTS (SELECT 1 FROM delivery d"
                        + "    WHERE d.order_id = l.checkout_id AND d.line_id = l.id)) AS delivered"
                        + " FROM order_line l"
                        + " JOIN checkout c ON c.id = l.checkout_id"
                        + " LEFT JOIN after_sale_budget b ON b.line_id = l.id"
                        + " WHERE l.checkout_id = ? AND l.id = ?",
                (rs, rowNum) -> new PurchasedLine(orderId, lineId, rs.getString("subject_id"),
                        rs.getLong("shop_id"), rs.getInt("quantity"), rs.getInt("refunded_units"),
                        rs.getBoolean("delivered"), rs.getLong("merchant_order_id"),
                        rs.getInt("line_no"), rs.getLong("product_id")),
                orderId, lineId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<PurchasedLine> findDeliveredLineForProduct(String subjectId, long productId) {
        List<PurchasedLine> rows = jdbc.query(
                "SELECT c.id AS checkout_id, l.id AS line_id, l.shop_id, l.quantity,"
                        + " COALESCE(b.refunded_units, 0) AS refunded_units,"
                        + " l.merchant_order_id, l.product_id,"
                        + " (SELECT COUNT(*) FROM order_line l2"
                        + "   WHERE l2.merchant_order_id = l.merchant_order_id"
                        + "     AND l2.id <= l.id) AS line_no"
                        + " FROM order_line l"
                        + " JOIN checkout c ON c.id = l.checkout_id"
                        + " LEFT JOIN after_sale_budget b ON b.line_id = l.id"
                        + " WHERE c.subject_id = ? AND l.product_id = ?"
                        + "   AND (EXISTS (SELECT 1 FROM fulfillment_task t"
                        + "        WHERE t.order_id = l.checkout_id AND t.line_id = l.id"
                        + "          AND t.state = 'DELIVERED')"
                        + "     OR EXISTS (SELECT 1 FROM delivery d"
                        + "        WHERE d.order_id = l.checkout_id AND d.line_id = l.id))"
                        + " ORDER BY l.id DESC LIMIT 1",
                (rs, rowNum) -> new PurchasedLine(rs.getLong("checkout_id"),
                        rs.getLong("line_id"), subjectId, rs.getLong("shop_id"),
                        rs.getInt("quantity"), rs.getInt("refunded_units"), true,
                        rs.getLong("merchant_order_id"), rs.getInt("line_no"),
                        rs.getLong("product_id")),
                subjectId, productId);
        return rows.stream().findFirst();
    }
}
