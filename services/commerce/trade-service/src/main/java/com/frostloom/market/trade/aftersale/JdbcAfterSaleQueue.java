package com.frostloom.market.trade.aftersale;

import java.sql.Timestamp;
import java.util.List;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Reads the open after-sale requests over Trade's own tables.
 *
 * <p>The product name is the one thing here that is not Trade's: the catalog
 * lives in {@code commerce}, which Trade holds a read-only grant on. That is a
 * grant, not a join across authorities — the catalog module keeps the write,
 * and this query only labels a line the operator is already judging.
 *
 * <p>The row is read as the buyer filed it. The reason and the refund amount
 * are the request's own snapshot, not a recomputation from today's prices:
 * an operator arbitrating a dispute judges what was asked for.
 */
public final class JdbcAfterSaleQueue implements AfterSaleQueue {

    /** The statuses that are still work; anything else is a result. */
    private static final List<String> OPEN = List.of("REQUESTED", "REFUNDING", "REFUND_UNKNOWN");

    private final JdbcTemplate jdbc;

    public JdbcAfterSaleQueue(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public List<Entry> open(String state, int limit) {
        String filter = state == null || state.isBlank() ? null : state.trim().toUpperCase();
        if (filter != null && !OPEN.contains(filter)) {
            throw new IllegalArgumentException("after-sale requests in state " + filter
                    + " are not open work");
        }
        int capped = Math.max(1, Math.min(limit, 500));
        String where = filter == null
                ? "WHERE r.status IN ('REQUESTED', 'REFUNDING', 'REFUND_UNKNOWN')"
                : "WHERE r.status = ?";
        String sql = "SELECT r.id, r.line_id, r.shop_id, r.subject_id, r.quantity, r.refund_cents,"
                + " r.reason, r.status, r.version, r.generation, r.created_at,"
                + " p.name AS product_name"
                + " FROM after_sale_request r"
                + " LEFT JOIN order_line l ON l.id = r.line_id"
                + " LEFT JOIN commerce.product p ON p.id = l.product_id"
                + " " + where
                + " ORDER BY r.created_at ASC, r.id ASC"
                + " LIMIT ?";
        Object[] args = filter == null ? new Object[] {capped} : new Object[] {filter, capped};
        return jdbc.query(sql, (rs, rowNum) -> {
            Timestamp created = rs.getTimestamp("created_at");
            String name = rs.getString("product_name");
            return new Entry(rs.getLong("id"), rs.getLong("line_id"), rs.getLong("shop_id"),
                    rs.getString("subject_id"), name == null ? "" : name, rs.getInt("quantity"),
                    rs.getLong("refund_cents"), rs.getString("reason"), rs.getString("status"),
                    rs.getLong("version"), rs.getLong("generation"),
                    created == null ? null : created.toInstant().toString());
        }, args);
    }
}
