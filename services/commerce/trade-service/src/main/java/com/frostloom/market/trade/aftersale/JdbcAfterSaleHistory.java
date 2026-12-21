package com.frostloom.market.trade.aftersale;

import com.frostloom.market.catalog.ProductNameReader;
import com.frostloom.market.media.MediaReferences;
import java.sql.Timestamp;
import java.util.List;
import java.util.Map;
import java.util.Objects;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Reads after-sale history from Trade's request table.
 *
 * <p>The product name is a read-only label resolved through the catalog's
 * {@link ProductNameReader}; every other field is the request's own snapshot,
 * so a later catalog change does not rewrite what the buyer filed. Lists are
 * newest first and capped at 500 rows; finished requests remain visible
 * because this is history, not the platform's open-work queue.
 */
public final class JdbcAfterSaleHistory implements AfterSaleHistory {

    private static final String SELECT = "SELECT r.id, r.line_id, r.shop_id, r.subject_id,"
            + " r.quantity, r.refund_cents, r.reason, r.evidence_refs_json, r.status, r.version,"
            + " r.generation, r.created_at, l.product_id AS product_id"
            + " FROM after_sale_request r"
            + " LEFT JOIN order_line l ON l.id = r.line_id";

    private final JdbcTemplate jdbc;
    private final ProductNameReader productNames;

    public JdbcAfterSaleHistory(DataSource dataSource, ProductNameReader productNames) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.productNames = productNames;
    }

    @Override
    public List<Entry> forSubject(String subjectId, int limit) {
        return query(" WHERE r.subject_id = ?"
                + " ORDER BY r.created_at DESC, r.id DESC LIMIT ?", subjectId, cap(limit));
    }

    @Override
    public List<Entry> forSubjectOrder(String subjectId, long orderId, int limit) {
        return query(" WHERE r.subject_id = ? AND l.checkout_id = ?"
                + " ORDER BY r.created_at DESC, r.id DESC LIMIT ?", subjectId, orderId, cap(limit));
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
        List<Pending> rows = jdbc.query(SELECT + where, (rs, rowNum) -> {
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

    private static int cap(int limit) {
        return Math.max(1, Math.min(limit, 500));
    }
}
