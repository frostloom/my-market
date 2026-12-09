package com.frostloom.market.marketing;

import java.time.Instant;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * The welfare read model, over the coupon tables.
 *
 * <p>Three facts the page cannot get from {@link CouponLedgerService}: how much
 * budget a template has left, whether the subject is already at its limit, and
 * whether an AVAILABLE row has quietly gone past its validity. All three are
 * one query each, and none of them writes: the ledger's status column stays the
 * ledger's, and the EXPIRED the page sees for a lapsed AVAILABLE coupon is
 * computed at read time from {@code expires_at}.
 *
 * <p>The clock is the caller's so the read is testable and so the deployment's
 * notion of "now" is one value for the whole response — a query that read
 * {@code NOW()} per row could straddle a template's end and offer it on one
 * line while refusing it on the next.
 */
public final class JdbcCouponWelfare implements CouponWelfare {

    private final JdbcTemplate jdbc;

    public JdbcCouponWelfare(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcCouponWelfare(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    /**
     * Active templates, with the subject's count against each one's limit.
     *
     * <p>The count is a correlated subquery rather than a join, so a template
     * the subject has never claimed still appears with a count of zero. A
     * template is claimable only when it is inside its window, under its budget,
     * and the subject holds fewer than its per-subject limit — the same three
     * conditions the claim path checks, evaluated here against one clock.
     */
    @Override
    public List<Offer> offers(String subjectId, Instant now) {
        return jdbc.query(
                "SELECT t.id, t.name, t.discount_cents, t.per_subject_limit, t.total_budget,"
                        + " t.claimed, t.valid_from, t.valid_until,"
                        + " (SELECT COUNT(*) FROM coupon_instance i"
                        + "   WHERE i.template_id = t.id AND i.subject_id = ?) AS held"
                        + " FROM coupon_template t"
                        + " WHERE t.status = 'ACTIVE'"
                        + " ORDER BY t.id",
                (rs, rowNum) -> {
                    int held = rs.getInt("held");
                    int limit = rs.getInt("per_subject_limit");
                    boolean inWindow = !now.isBefore(rs.getTimestamp("valid_from").toInstant())
                            && now.isBefore(rs.getTimestamp("valid_until").toInstant());
                    boolean hasBudget = rs.getInt("claimed") < rs.getInt("total_budget");
                    boolean claimable = inWindow && hasBudget && held < limit;
                    return new Offer(rs.getLong("id"), rs.getString("name"),
                            rs.getLong("discount_cents"), held >= limit, claimable);
                }, subjectId);
    }

    /**
     * The subject's coupons, newest first.
     *
     * <p>The status is the stored one except for an AVAILABLE row whose
     * validity has passed: that reads EXPIRED, because nothing has rewritten the
     * column and a page that trusted it would show a coupon the checkout
     * refuses. A LOCKED or REDEEMED coupon keeps its status whatever the clock
     * says — it is already spoken for.
     */
    @Override
    public List<Owned> ownedBy(String subjectId, Instant now) {
        return jdbc.query(
                "SELECT i.id, i.template_id, i.status, i.expires_at, t.name, t.discount_cents"
                        + " FROM coupon_instance i JOIN coupon_template t ON t.id = i.template_id"
                        + " WHERE i.subject_id = ?"
                        + " ORDER BY i.id DESC",
                (rs, rowNum) -> owned(rs, now), subjectId);
    }

    /**
     * One instance, filtered by its owner in the query.
     *
     * <p>The subject is in the WHERE clause rather than a comparison after the
     * read: a coupon id from a request body must not even be looked up if it is
     * not the caller's, so a refusal cannot depend on how the caller reads the
     * answer.
     */
    @Override
    public Optional<Owned> owned(String subjectId, long instanceId, Instant now) {
        return jdbc.query(
                "SELECT i.id, i.template_id, i.status, i.expires_at, t.name, t.discount_cents"
                        + " FROM coupon_instance i JOIN coupon_template t ON t.id = i.template_id"
                        + " WHERE i.id = ? AND i.subject_id = ?",
                (rs, rowNum) -> owned(rs, now), instanceId, subjectId).stream().findFirst();
    }

    private static Owned owned(java.sql.ResultSet rs, Instant now) throws java.sql.SQLException {
        String stored = rs.getString("status");
        boolean lapsed = !rs.getTimestamp("expires_at").toInstant().isAfter(now);
        String status = "AVAILABLE".equals(stored) && lapsed ? "EXPIRED" : stored;
        return new Owned(rs.getLong("id"), rs.getLong("template_id"), rs.getString("name"),
                status, rs.getLong("discount_cents"));
    }
}
