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
