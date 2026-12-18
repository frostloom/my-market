package com.frostloom.market.trade.order;

import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/** Reads the merchant dashboard counters from the trade-owned tables. */
public final class JdbcShopOverviewReader implements ShopOverviewReader {

    private final JdbcTemplate jdbc;

    public JdbcShopOverviewReader(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public Overview forShop(long shopId) {
        long[] sales = new long[2];
        jdbc.query("SELECT COUNT(DISTINCT l.checkout_id) AS orders,"
                        + " COALESCE(SUM(l.allocated_cents), 0) AS cents"
                        + " FROM order_line l JOIN checkout c ON c.id = l.checkout_id"
                        + " WHERE l.shop_id = ? AND c.status = 'PAID'",
                rs -> {
                    sales[0] = rs.getLong("orders");
                    sales[1] = rs.getLong("cents");
                }, shopId);
        long pendingShipments = count(
                "SELECT COUNT(*) FROM fulfillment_task t JOIN order_line l ON l.id = t.line_id"
                        + " WHERE l.shop_id = ? AND t.state = 'READY'", shopId);
        long pendingDecisions = count(
                "SELECT COUNT(*) FROM after_sale_request WHERE shop_id = ? AND status = 'REQUESTED'",
                shopId);
        long refunding = count(
                "SELECT COUNT(*) FROM after_sale_request WHERE shop_id = ?"
                        + " AND status IN ('REFUNDING', 'REFUND_UNKNOWN')", shopId);
        return new Overview(shopId, sales[0], sales[1], pendingShipments, pendingDecisions,
                refunding);
    }

    private long count(String sql, long shopId) {
        Long value = jdbc.queryForObject(sql, Long.class, shopId);
        return value == null ? 0 : value;
    }
}
