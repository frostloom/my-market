package com.frostloom.market.trade.order;

import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * Reads orders from the tables the checkout wrote.
 *
 * <p>The order is the checkout; the merchant orders are its per-shop split.
 * Everything here is a read of stored snapshots, never of the catalog: the
 * buyer sees the prices they accepted, not today's.
 */
public final class JdbcOrderReader implements OrderReader, AutoCloseable {

    private final JdbcTemplate jdbc;

    public JdbcOrderReader(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcOrderReader(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own.
    }

    @Override
    public Optional<OrderView> find(long checkoutId) {
        List<Head> heads = jdbc.query(
                "SELECT id, subject_id, payable_cents, quote_version, status, created_at"
                        + " FROM checkout WHERE id = ?",
                (rs, rowNum) -> new Head(rs.getLong("id"), rs.getString("subject_id"),
                        rs.getLong("payable_cents"), rs.getLong("quote_version"),
                        rs.getString("status"), rs.getTimestamp("created_at").toInstant()),
                checkoutId);
        return heads.stream().findFirst().map(head -> read(head, linesOf(List.of(head.id())),
                merchantOrdersOf(head.id())));
    }

    @Override
    public List<OrderView> listFor(String subjectId) {
        List<Head> heads = jdbc.query(
                "SELECT id, subject_id, payable_cents, quote_version, status, created_at"
                        + " FROM checkout WHERE subject_id = ? ORDER BY id DESC",
                (rs, rowNum) -> new Head(rs.getLong("id"), rs.getString("subject_id"),
                        rs.getLong("payable_cents"), rs.getLong("quote_version"),
                        rs.getString("status"), rs.getTimestamp("created_at").toInstant()),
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
                merchantOrderIds);
    }

    /** The lines of several checkouts in one query, keyed by checkout. */
    private Map<Long, List<OrderLineView>> linesOf(List<Long> checkoutIds) {
        Map<Long, List<OrderLineView>> byCheckout = new LinkedHashMap<>();
        String placeholders = String.join(",", checkoutIds.stream().map(id -> "?").toList());
        // The product name is read live because the buyer's page has to say
        // what was bought. It is a label, not a price: the snapshot above still
        // carries what was agreed, and a renamed product does not change it.
        // The catalog lives in the `commerce` schema, as it does in production;
        // Trade holds a SELECT grant on `commerce.product` (READ_ONLY_GRANTS).
        jdbc.query("SELECT l.checkout_id, l.id, l.sku_id, l.product_id, l.shop_id, l.quantity,"
                        + " l.unit_price_cents, l.allocated_cents, t.state, p.name AS product_name"
                        + " FROM order_line l"
                        + " LEFT JOIN fulfillment_task t"
                        + "   ON t.order_id = l.checkout_id AND t.line_id = l.id"
                        + " LEFT JOIN commerce.product p ON p.id = l.product_id"
                        + " WHERE l.checkout_id IN (" + placeholders + ") ORDER BY l.id",
                rs -> {
                    String name = rs.getString("product_name");
                    byCheckout.computeIfAbsent(rs.getLong("checkout_id"), k -> new ArrayList<>())
                            .add(new OrderLineView(rs.getLong("id"), rs.getLong("sku_id"),
                                    rs.getLong("product_id"), rs.getLong("shop_id"),
                                    rs.getLong("quantity"), rs.getLong("unit_price_cents"),
                                    rs.getLong("allocated_cents"), rs.getString("state"),
                                    name == null ? "" : name));
                },
                checkoutIds.toArray());
        return byCheckout;
    }

    private List<Long> merchantOrdersOf(long checkoutId) {
        return jdbc.query("SELECT id FROM merchant_order WHERE checkout_id = ? ORDER BY id",
                (rs, rowNum) -> rs.getLong(1), checkoutId);
    }

    private record Head(long id, String subjectId, long payableCents, long quoteVersion,
            String status, java.time.Instant createdAt) {
    }
}
