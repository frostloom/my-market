package com.frostloom.market.trade.analytics;

import com.frostloom.market.analytics.AnalyticsFactOutbox;
import com.frostloom.market.analytics.CommerceFacts;
import com.frostloom.market.trade.order.Checkout;
import com.frostloom.market.trade.order.FulfillmentGroup;
import com.frostloom.market.trade.order.MerchantOrder;
import com.frostloom.market.trade.order.OrderLine;
import java.time.Instant;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import javax.sql.DataSource;
import org.springframework.dao.DataAccessException;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Builds the trade facts from committed aggregates and appends them to the
 * analytics outbox through the caller's transaction.
 *
 * <p>The shop-to-merchant mapping is a read of Commerce Core's {@code shop}
 * table (the trade account's read-only grant). If that read is unavailable the
 * fact is still recorded with the zero merchant reference rather than failing
 * an order that has already taken the buyer's stock; the missing dimension is
 * visible as the {@code 0} bucket in analytics.
 */
public final class JdbcTradeFactRecorder implements TradeFactRecorder {

    private final JdbcTemplate jdbc;
    private final AnalyticsFactOutbox outbox;

    public JdbcTradeFactRecorder(DataSource dataSource, AnalyticsFactOutbox outbox) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.outbox = outbox;
    }

    @Override
    public void checkoutConfirmed(Checkout checkout, String buyerSubjectId, Instant occurredAt,
            Instant paymentDeadline) {
        Map<Long, Long> groupByLine = new HashMap<>();
        for (FulfillmentGroup group : checkout.fulfillmentGroups()) {
            for (long lineId : group.lineIds()) {
                groupByLine.put(lineId, group.groupId());
            }
        }
        Map<Long, OrderLine> linesById = new HashMap<>();
        for (OrderLine line : checkout.lines()) {
            linesById.put(line.lineId(), line);
        }
        for (MerchantOrder merchantOrder : checkout.merchantOrders()) {
            List<CommerceFacts.CheckoutLine> lines = new ArrayList<>();
            int lineNo = 0;
            for (long lineId : merchantOrder.lineIds()) {
                OrderLine line = linesById.get(lineId);
                if (line == null) {
                    continue;
                }
                lineNo++;
                lines.add(new CommerceFacts.CheckoutLine(lineNo, line.productId(),
                        line.quantity(), line.allocatedCents(),
                        groupByLine.getOrDefault(lineId, 0L)));
            }
            if (lines.isEmpty()) {
                continue;
            }
            outbox.record(CommerceFacts.checkoutConfirmed(checkout.checkoutId(),
                    merchantOrder.merchantOrderId(), buyerSubjectId, merchantOrder.shopId(),
                    merchantOfShop(merchantOrder.shopId()), paymentDeadline, lines, occurredAt));
        }
    }

    @Override
    public void paymentSucceeded(long checkoutId, long paymentAttemptId, String buyerSubjectId,
            long paidAmountMinor, String currency, boolean validCheckoutPayment,
            Instant occurredAt) {
        outbox.record(CommerceFacts.paymentSucceeded(checkoutId, paymentAttemptId,
                buyerSubjectId, paidAmountMinor, currency, validCheckoutPayment, occurredAt));
    }

    @Override
    public void refundSucceeded(long refundId, long merchantOrderId, int lineNo, long checkoutId,
            String buyerSubjectId, long shopId, long productId, int refundedQuantity,
            long refundMinor, String refundKind, Instant occurredAt) {
        outbox.record(CommerceFacts.refundSucceeded(refundId, merchantOrderId, lineNo, checkoutId,
                buyerSubjectId, shopId, productId, refundedQuantity, refundMinor, refundKind,
                occurredAt));
    }

    @Override
    public void fulfillmentCompleted(long taskId, Instant occurredAt) {
        List<Group> groups = jdbc.query(
                "SELECT g.id, g.kind, g.checkout_id, c.subject_id AS buyer_subject_id"
                        + " FROM fulfillment_task t"
                        + " JOIN fulfillment_group g ON g.id = t.group_id"
                        + " JOIN checkout c ON c.id = g.checkout_id"
                        + " WHERE t.id = ?",
                (rs, rowNum) -> new Group(rs.getLong("id"), rs.getString("kind"),
                        rs.getLong("checkout_id"), rs.getString("buyer_subject_id")),
                taskId);
        if (groups.isEmpty()) {
            return;
        }
        Group group = groups.get(0);
        Integer pending = jdbc.queryForObject(
                "SELECT COUNT(*) FROM fulfillment_task WHERE group_id = ?"
                        + " AND state NOT IN ('DELIVERED', 'CANCELLED', 'FAILED')",
                Integer.class, group.groupId());
        if (pending != null && pending > 0) {
            return;
        }
        List<DeliveredRow> rows = jdbc.query(
                "SELECT l.id, l.merchant_order_id, l.shop_id, l.product_id, l.quantity,"
                        + " (SELECT COUNT(*) FROM order_line l2"
                        + "   WHERE l2.merchant_order_id = l.merchant_order_id"
                        + "     AND l2.id <= l.id) AS line_no"
                        + " FROM fulfillment_task t"
                        + " JOIN order_line l ON l.id = t.line_id"
                        + " WHERE t.group_id = ? AND t.state = 'DELIVERED'"
                        + " ORDER BY l.merchant_order_id, l.id",
                (rs, rowNum) -> new DeliveredRow(rs.getLong("merchant_order_id"),
                        rs.getLong("shop_id"), rs.getInt("line_no"),
                        rs.getLong("product_id"), rs.getLong("quantity")),
                group.groupId());
        if (rows.isEmpty()) {
            return;
        }
        jdbc.update("UPDATE fulfillment_group SET status = 'DELIVERED',"
                        + " completed_at = CURRENT_TIMESTAMP WHERE id = ? AND status = 'READY'",
                group.groupId());
        Map<Long, List<DeliveredRow>> byMerchant = new java.util.LinkedHashMap<>();
        for (DeliveredRow row : rows) {
            byMerchant.computeIfAbsent(row.merchantOrderId(), id -> new ArrayList<>()).add(row);
        }
        for (Map.Entry<Long, List<DeliveredRow>> entry : byMerchant.entrySet()) {
            List<DeliveredRow> merchantLines = entry.getValue();
            long shopId = merchantLines.get(0).shopId();
            List<CommerceFacts.DeliveredLine> lines = new ArrayList<>(merchantLines.size());
            for (DeliveredRow line : merchantLines) {
                lines.add(new CommerceFacts.DeliveredLine(line.lineNo(), line.productId(),
                        line.quantity(), true));
            }
            outbox.record(CommerceFacts.fulfillmentCompleted(group.groupId(),
                    group.checkoutId(), entry.getKey(), group.buyerSubjectId(), shopId,
                    merchantOfShop(shopId), group.kind(), lines, occurredAt));
        }
    }

    private record Group(long groupId, String kind, long checkoutId, String buyerSubjectId) {
    }

    private record DeliveredRow(long merchantOrderId, long shopId, int lineNo, long productId,
            long quantity) {
    }

    private long merchantOfShop(long shopId) {
        try {
            List<Long> merchants = jdbc.query(
                    "SELECT merchant_id FROM shop WHERE id = ?",
                    (rs, rowNum) -> rs.getLong(1), shopId);
            return merchants.stream().findFirst().orElse(0L);
        } catch (DataAccessException unavailable) {
            return 0L;
        }
    }
}
