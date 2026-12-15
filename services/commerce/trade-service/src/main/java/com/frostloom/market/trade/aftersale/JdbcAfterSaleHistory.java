package com.frostloom.market.trade.aftersale;

import java.sql.Timestamp;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Reads after-sale history from Trade's request table.
 *
 * <p>The product name is a read-only label from {@code commerce.product},
 * joined through the order line. Every other field is the request's own
 * snapshot, so a later catalog change does not rewrite what the buyer filed.
 * Lists are newest first and capped at 500 rows; finished requests remain
 * visible because this is history, not the platform's open-work queue.
 */
public final class JdbcAfterSaleHistory implements AfterSaleHistory {

    private static final String SELECT = "SELECT r.id, r.line_id, r.shop_id, r.subject_id,"
            + " r.quantity, r.refund_cents, r.reason, r.status, r.version, r.generation,"
            + " r.created_at, p.name AS product_name"
            + " FROM after_sale_request r"
            + " LEFT JOIN order_line l ON l.id = r.line_id"
            + " LEFT JOIN commerce.product p ON p.id = l.product_id";

    private final JdbcTemplate jdbc;

    public JdbcAfterSaleHistory(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public List<Entry> forSubject(String subjectId, int limit) {
        return query(" WHERE r.subject_id = ?"
                + " ORDER BY r.created_at DESC, r.id DESC LIMIT ?", subjectId, cap(limit));
    }

    @Override
    public Optional<Entry> findForSubject(long requestId, String subjectId) {
        return query(" WHERE r.id = ? AND r.subject_id = ?", requestId, subjectId)
                .stream()
                .findFirst();
    }

    @Override
    public List<Entry> forShop(long shopId, int limit) {
        return query(" WHERE r.shop_id = ?"
                + " ORDER BY r.created_at DESC, r.id DESC LIMIT ?", shopId, cap(limit));
    }

    @Override
    public Optional<Entry> findForShop(long requestId, long shopId) {
        return query(" WHERE r.id = ? AND r.shop_id = ?", requestId, shopId)
                .stream()
                .findFirst();
    }

    private List<Entry> query(String where, Object... args) {
        return jdbc.query(SELECT + where, (rs, rowNum) -> {
            Timestamp created = rs.getTimestamp("created_at");
            String name = rs.getString("product_name");
            return new Entry(rs.getLong("id"), rs.getLong("line_id"), rs.getLong("shop_id"),
                    rs.getString("subject_id"), name == null ? "" : name, rs.getInt("quantity"),
                    rs.getLong("refund_cents"), rs.getString("reason"), rs.getString("status"),
                    rs.getLong("version"), rs.getLong("generation"),
                    created == null ? null : created.toInstant().toString());
        }, args);
    }

    private static int cap(int limit) {
        return Math.max(1, Math.min(limit, 500));
    }
}
