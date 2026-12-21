package com.frostloom.market.trade.aftersale;

import com.frostloom.market.catalog.ProductNameReader;
import com.frostloom.market.media.MediaReferences;
import java.sql.Timestamp;
import java.util.List;
import java.util.Map;
import java.util.Objects;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Reads the open after-sale requests over Trade's own tables.
 *
 * <p>The product name is resolved through the catalog's
 * {@link ProductNameReader} after reading the request and its order line, so
 * the query never joins another authority's table and the catalog module keeps
 * the write.
 *
 * <p>The row is read as the buyer filed it. The reason and the refund amount
 * are the request's own snapshot, not a recomputation from today's prices:
 * an operator arbitrating a dispute judges what was asked for.
 */
public final class JdbcAfterSaleQueue implements AfterSaleQueue {

    /** The statuses that are still work; anything else is a result. */
    private static final List<String> OPEN = List.of("REQUESTED", "REFUNDING", "REFUND_UNKNOWN");

    private final JdbcTemplate jdbc;
    private final ProductNameReader productNames;

    public JdbcAfterSaleQueue(DataSource dataSource, ProductNameReader productNames) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.productNames = productNames;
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
                + " r.reason, r.evidence_refs_json, r.status, r.version, r.generation, r.created_at,"
                + " l.product_id AS product_id"
                + " FROM after_sale_request r"
                + " LEFT JOIN order_line l ON l.id = r.line_id"
                + " " + where
                + " ORDER BY r.created_at ASC, r.id ASC"
                + " LIMIT ?";
        Object[] args = filter == null ? new Object[] {capped} : new Object[] {filter, capped};
        List<Pending> rows = jdbc.query(sql, (rs, rowNum) -> {
            Timestamp created = rs.getTimestamp("created_at");
            Long productId = rs.getObject("product_id") == null
                    ? null : rs.getLong("product_id");
            return new Pending(rs.getLong("id"), rs.getLong("line_id"), rs.getLong("shop_id"),
                    rs.getString("subject_id"), productId, rs.getInt("quantity"),
                    rs.getLong("refund_cents"), rs.getString("reason"),
                    MediaReferences.decode(rs.getString("evidence_refs_json")),
                    rs.getString("status"), rs.getLong("version"), rs.getLong("generation"),
                    created == null ? null : created.toInstant().toString());
        }, args);
        Map<Long, String> names = productNames.namesOf(rows.stream()
                .map(Pending::productId)
                .filter(Objects::nonNull)
                .toList());
        return rows.stream().map(row -> new Entry(row.id(), row.lineId(), row.shopId(),
                row.subjectId(), row.productId() == null ? ""
                        : names.getOrDefault(row.productId(), ""),
                row.quantity(), row.refundCents(), row.reason(), row.status(), row.version(),
                row.generation(), row.createdAt(), row.evidenceRefs())).toList();
    }

    private record Pending(long id, long lineId, long shopId, String subjectId, Long productId,
            int quantity, long refundCents, String reason, List<String> evidenceRefs,
            String status, long version, long generation, String createdAt) {
    }
}
