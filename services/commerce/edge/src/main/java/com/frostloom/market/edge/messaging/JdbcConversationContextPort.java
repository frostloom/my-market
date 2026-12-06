package com.frostloom.market.edge.messaging;

import com.frostloom.market.messaging.ConversationContextPort;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Resolves a conversation's context to the buyer and shop it belongs to.
 *
 * <p>A conversation is between one buyer and one shop, so the "order" it names
 * is a {@code merchant_order} — one merchant's part of a checkout — not the
 * cross-merchant checkout. The buyer is the checkout's subject; the shop is the
 * merchant order's. A product's shop is the product row's.
 *
 * <p>These reads are values, not joins across authorities: each query touches
 * one table and returns an id, which is the shape the port promises.
 */
public final class JdbcConversationContextPort implements ConversationContextPort {

    private final JdbcTemplate jdbc;

    public JdbcConversationContextPort(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public Optional<OrderContext> order(long merchantOrderId) {
        List<OrderContext> rows = jdbc.query(
                "SELECT c.subject_id, o.shop_id FROM merchant_order o"
                        + " JOIN checkout c ON c.id = o.checkout_id WHERE o.id = ?",
                (rs, rowNum) -> new OrderContext(rs.getString("subject_id"), rs.getLong("shop_id")),
                merchantOrderId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<Long> shopOfProduct(long productId) {
        List<Long> rows = jdbc.query("SELECT shop_id FROM product WHERE id = ?",
                (rs, rowNum) -> rs.getLong("shop_id"), productId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<OrderContext> afterSale(long afterSaleId) {
        List<OrderContext> rows = jdbc.query(
                "SELECT subject_id, shop_id FROM after_sale_request WHERE id = ?",
                (rs, rowNum) -> new OrderContext(rs.getString("subject_id"),
                        rs.getLong("shop_id")),
                afterSaleId);
        return rows.stream().findFirst();
    }
}
