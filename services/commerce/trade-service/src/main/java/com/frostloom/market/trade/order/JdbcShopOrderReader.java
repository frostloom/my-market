package com.frostloom.market.trade.order;

import java.sql.Timestamp;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Reads a shop's orders from the tables checkout wrote.
 *
 * <p>Scoped by {@code order_line.shop_id}, never by the checkout: one checkout
 * can split across shops, and a merchant must see only the lines they sold —
 * including the allocated amount, which is the shop's share of the payable
 * total after any discount was spread, not the buyer's whole payment.
 *
 * <p>The product name is read live from {@code commerce.product} (trade holds a
 * SELECT grant); the price is the immutable line snapshot. A merchant renaming a
 * product does not change what the buyer agreed to pay, so the two are read
 * differently on purpose.
 */
public final class JdbcShopOrderReader implements ShopOrderReader {

    private final JdbcTemplate jdbc;

    public JdbcShopOrderReader(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public List<ShopOrder> forShop(long shopId) {
        List<Long> orderIds = jdbc.query(
                "SELECT DISTINCT checkout_id FROM order_line WHERE shop_id = ? ORDER BY checkout_id DESC",
                (rs, rowNum) -> rs.getLong(1), shopId);
        return orders(orderIds, shopId);
    }

    @Override
    public Optional<ShopOrder> findForShop(long shopId, long orderId) {
        return orders(List.of(orderId), shopId).stream().findFirst();
    }

    /** Reads the heads and this shop's lines for several checkouts. */
    private List<ShopOrder> orders(List<Long> orderIds, long shopId) {
        if (orderIds.isEmpty()) {
            return List.of();
        }
        String placeholders = String.join(",", orderIds.stream().map(id -> "?").toList());

        Map<Long, Head> heads = new LinkedHashMap<>();
        jdbc.query("SELECT id, status, created_at FROM checkout WHERE id IN (" + placeholders + ")",
                rs -> {
                    heads.put(rs.getLong("id"), new Head(rs.getLong("id"), rs.getString("status"),
                            rs.getTimestamp("created_at")));
                },
                orderIds.toArray());

        Map<Long, List<ShopLine>> lines = new LinkedHashMap<>();
        Object[] args = new Object[orderIds.size() + 1];
        for (int i = 0; i < orderIds.size(); i += 1) {
            args[i] = orderIds.get(i);
        }
        args[orderIds.size()] = shopId;
        jdbc.query("SELECT l.checkout_id, l.id, l.product_id, l.quantity, l.unit_price_cents,"
                        + " l.allocated_cents, t.state, t.version AS unit_version,"
                        + " p.name AS product_name"
                        + " FROM order_line l"
                        + " LEFT JOIN fulfillment_task t"
                        + "   ON t.order_id = l.checkout_id AND t.line_id = l.id"
                        + " LEFT JOIN commerce.product p ON p.id = l.product_id"
                        + " WHERE l.checkout_id IN (" + placeholders + ") AND l.shop_id = ?"
                        + " ORDER BY l.id",
                rs -> {
                    String name = rs.getString("product_name");
                    lines.computeIfAbsent(rs.getLong("checkout_id"), k -> new ArrayList<>())
                            .add(new ShopLine(rs.getLong("id"), rs.getLong("product_id"),
                                    name == null ? "" : name, rs.getLong("quantity"),
                                    rs.getLong("unit_price_cents"), rs.getLong("allocated_cents"),
                                    rs.getString("state"), rs.getLong("unit_version")));
                },
                args);

        List<ShopOrder> orders = new ArrayList<>();
        for (Long orderId : orderIds) {
            Head head = heads.get(orderId);
            List<ShopLine> own = lines.getOrDefault(orderId, List.of());
            // A checkout that holds none of this shop's lines is not this
            // shop's order, even if the id was asked for.
            if (head == null || own.isEmpty()) {
                continue;
            }
            orders.add(new ShopOrder(head.id(), shopId, head.status(),
                    head.createdAt() == null ? null : head.createdAt().toInstant().toString(), own));
        }
        return orders;
    }

    private record Head(long id, String status, Timestamp createdAt) {
    }
}
