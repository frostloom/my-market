package com.frostloom.market.trade.aftersale;

import com.frostloom.market.media.MediaReferences;

import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * JDBC persistence for after-sale requests.
 *
 * <p>The reservation is the interesting statement. It is a conditional update on
 * the budget row — {@code reserved_units + ? <= line_quantity - refunded_units} —
 * so the database, under the row lock, decides whether the units are still
 * there. When it matches no row the request is refused, and two concurrent
 * requests for the last unit cannot both succeed.
 */
public final class JdbcAfterSaleStore implements AfterSaleRepository, PaidLinePort, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;

    public JdbcAfterSaleStore(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcAfterSaleStore(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
        PlatformTransactionManager manager = new DataSourceTransactionManager(dataSource);
        this.transaction = new TransactionTemplate(manager);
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

    // ---- PaidLinePort ----

    /**
     * Reads the line and its confirm-time snapshot.
     *
     * <p>The paid amount is the line's {@code allocated_cents}, never a live
     * price; the kind comes from the fulfilment group the line belongs to.
     */
    @Override
    public Optional<Line> findLine(long lineId) {
        List<Line> rows = jdbc.query(
                "SELECT l.id, c.subject_id, l.shop_id, l.quantity, l.allocated_cents, c.status,"
                        + " g.kind, l.beneficiary_workspace_id, l.checkout_id,"
                        + " l.merchant_order_id, l.product_id,"
                        + " (SELECT COUNT(*) FROM order_line l2"
                        + "   WHERE l2.merchant_order_id = l.merchant_order_id"
                        + "     AND l2.id <= l.id) AS line_no"
                        + " FROM order_line l"
                        + " JOIN checkout c ON c.id = l.checkout_id"
                        + " LEFT JOIN fulfillment_group_line gl ON gl.line_id = l.id"
                        + " LEFT JOIN fulfillment_group g ON g.id = gl.group_id"
                        + " WHERE l.id = ?",
                (rs, rowNum) -> new Line(rs.getLong("id"), rs.getString("subject_id"),
                        rs.getLong("shop_id"), rs.getLong("quantity"), rs.getLong("allocated_cents"),
                        rs.getString("status"), rs.getString("kind"),
                        rs.getLong("beneficiary_workspace_id"), rs.getLong("checkout_id"),
                        rs.getLong("merchant_order_id"), rs.getInt("line_no"),
                        rs.getLong("product_id")),
                lineId);
        return rows.stream().findFirst();
    }

    /** Runs the body in one transaction: terminal refund state and its fact commit together. */
    public void inTransaction(Runnable body) {
        transaction.executeWithoutResult(status -> body.run());
    }

    // ---- AfterSaleRepository ----

    /**
     * Takes the budget and inserts the request atomically.
     *
     * <p>The conditional update is the check: when it matches no row the units
     * are gone, and the caller gets a refusal rather than a request that would
     * over-refund. The insert follows only after the update has succeeded, in
     * the same transaction, so a failure either way rolls both back.
     */
    @Override
    public long reserveAndCreate(long lineId, String subjectId, long shopId, int quantity,
            String reason, String commandKey, int unitOffset, long refundCents) {
        return reserveAndCreate(lineId, subjectId, shopId, quantity, reason, commandKey,
                unitOffset, refundCents, List.of());
    }

    @Override
    public long reserveAndCreate(long lineId, String subjectId, long shopId, int quantity,
            String reason, String commandKey, int unitOffset, long refundCents,
            List<String> evidenceRefs) {
        return transaction.execute(status -> {
            // A retried buyer command is checked first: reserving before the
            // duplicate-key check would take the units and then roll back,
            // which is fine in one transaction but refuses the replay whenever
            // the first reservation already spent the line.
            Optional<Long> replay = findReplay(subjectId, commandKey);
            if (replay.isPresent()) {
                return replay.get();
            }
            int taken = jdbc.update(
                    "UPDATE after_sale_budget SET reserved_units = reserved_units + ?"
                            + " WHERE line_id = ? AND reserved_units + ? + refunded_units <= line_quantity",
                    quantity, lineId, quantity);
            if (taken == 0) {
                throw new IllegalStateException("line " + lineId + " has no budget for " + quantity
                        + " more units");
            }
            try {
                jdbc.update("INSERT INTO after_sale_request"
                                + " (line_id, subject_id, shop_id, quantity, reason,"
                                + " evidence_refs_json, command_key, refund_cents, status, version,"
                                + " generation, reversed_cents)"
                                + " VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'REQUESTED', 0, 1, 0)",
                        lineId, subjectId, shopId, quantity, reason,
                        MediaReferences.encode(evidenceRefs), commandKey, refundCents);
            } catch (DuplicateKeyException concurrentReplay) {
                // Another thread inserted the same command between the lookup
                // and this insert. Its row is the request; roll ours back and
                // return the one that exists.
                status.setRollbackOnly();
                return findReplay(subjectId, commandKey)
                        .orElseThrow(() -> new IllegalStateException(
                                "duplicate command with no visible request", concurrentReplay));
            }
            long requestId = jdbc.queryForObject("SELECT LAST_INSERT_ID()", Long.class);
            // The refund reference is minted from the id, once, so two
            // same-sized refunds on one line never share a channel key.
            jdbc.update("UPDATE after_sale_request SET request_ref = ? WHERE id = ?",
                    "mall-refund:" + requestId, requestId);
            return requestId;
        });
    }

    private Optional<Long> findReplay(String subjectId, String commandKey) {
        List<Long> ids = jdbc.query(
                "SELECT id FROM after_sale_request WHERE subject_id = ? AND command_key = ?",
                (rs, rowNum) -> rs.getLong("id"), subjectId, commandKey);
        return ids.stream().findFirst();
    }

    @Override
    public Optional<Request> find(long requestId) {
        List<Request> rows = jdbc.query(
                "SELECT id, line_id, subject_id, shop_id, quantity, reason, evidence_refs_json,"
                        + " refund_cents, status, version, reversed_cents, generation"
                        + " FROM after_sale_request WHERE id = ?",
                (rs, rowNum) -> new Request(rs.getLong("id"), rs.getLong("line_id"),
                        rs.getString("subject_id"), rs.getLong("shop_id"), rs.getInt("quantity"),
                        rs.getString("reason"), rs.getLong("refund_cents"), rs.getString("status"),
                        rs.getLong("version"), rs.getLong("reversed_cents"), rs.getLong("generation"),
                        MediaReferences.decode(rs.getString("evidence_refs_json"))),
                requestId);
        return rows.stream().findFirst();
    }

    @Override
    public void save(Request request) {
        int moved = jdbc.update(
                "UPDATE after_sale_request SET status = ?, version = version + 1, generation = ?,"
                        + " reversed_cents = ? WHERE id = ? AND version = ?",
                request.status(), request.generation(), request.reversedCents(), request.requestId(),
                request.version());
        if (moved == 0) {
            throw new IllegalStateException("after-sale request " + request.requestId()
                    + " moved under us");
        }
    }

    /**
     * Releases a rejected request's units.
     *
     * <p>Called from {@code save} when the new status is REJECTED; a rejection is
     * the one transition that returns budget to the line.
     */
    @Override
    public void saveRejecting(Request request) {
        transaction.executeWithoutResult(status -> {
            save(request);
            int released = jdbc.update(
                    "UPDATE after_sale_budget SET reserved_units = reserved_units - ?"
                            + " WHERE line_id = ? AND reserved_units >= ?",
                    request.quantity(), request.lineId(), request.quantity());
            if (released == 0) {
                throw new IllegalStateException("line " + request.lineId()
                        + " has no reservation to release for request " + request.requestId());
            }
        });
    }

    @Override
    public int reservedQuantity(long lineId) {
        Integer reserved = jdbc.queryForObject(
                "SELECT COALESCE(reserved_units, 0) FROM after_sale_budget WHERE line_id = ?",
                Integer.class, lineId);
        return reserved == null ? 0 : reserved;
    }

    @Override
    public int refundedQuantity(long lineId) {
        Integer refunded = jdbc.queryForObject(
                "SELECT COALESCE(refunded_units, 0) FROM after_sale_budget WHERE line_id = ?",
                Integer.class, lineId);
        return refunded == null ? 0 : refunded;
    }

    /**
     * Turns reserved units into refunded units in one statement.
     *
     * <p>The budget never holds more than the line: reserved plus refunded is
     * bounded by a CHECK constraint, so a bug that refunds twice cannot commit.
     */
    @Override
    public void recordRefunded(long lineId, int quantity) {
        int moved = jdbc.update(
                "UPDATE after_sale_budget SET reserved_units = reserved_units - ?,"
                        + " refunded_units = refunded_units + ?"
                        + " WHERE line_id = ? AND reserved_units >= ?",
                quantity, quantity, lineId, quantity);
        if (moved == 0) {
            throw new IllegalStateException("line " + lineId + " has no reserved units to settle");
        }
    }

    @Override
    public void recordReversed(long requestId, long reversedCents) {
        jdbc.update("UPDATE after_sale_request SET reversed_cents = reversed_cents + ? WHERE id = ?",
                reversedCents, requestId);
    }

    @Override
    public List<CheckoutCoupon> checkoutCoupons(long checkoutId) {
        return jdbc.query(
                "SELECT coupon_id, compensable FROM checkout_coupon WHERE checkout_id = ?"
                        + " ORDER BY coupon_id",
                (rs, rowNum) -> new CheckoutCoupon(rs.getLong("coupon_id"),
                        rs.getBoolean("compensable")),
                checkoutId);
    }

    @Override
    public boolean checkoutFullyRefunded(long checkoutId) {
        Integer remaining = jdbc.queryForObject(
                "SELECT COUNT(*) FROM order_line l"
                        + " JOIN after_sale_budget b ON b.line_id = l.id"
                        + " WHERE l.checkout_id = ? AND b.refunded_units < b.line_quantity",
                Integer.class, checkoutId);
        return remaining != null && remaining == 0;
    }

    @Override
    public void recordCouponCompensation(long refundId, long checkoutId, long couponId,
            boolean frozenCompensable, boolean fullRefund, String status, Long replacementCouponId,
            String detail) {
        jdbc.update("INSERT INTO after_sale_coupon_compensation"
                        + " (refund_id, checkout_id, coupon_id, frozen_compensable, full_refund,"
                        + " status, replacement_coupon_id, detail) VALUES (?, ?, ?, ?, ?, ?, ?, ?)"
                        + " ON DUPLICATE KEY UPDATE refund_id = refund_id",
                refundId, checkoutId, couponId, frozenCompensable, fullRefund, status,
                replacementCouponId, detail);
    }

    @Override
    public void updateCouponCompensation(long refundId, long couponId, String status,
            Long replacementCouponId, String detail) {
        jdbc.update("UPDATE after_sale_coupon_compensation"
                        + " SET status = ?, replacement_coupon_id = ?, detail = ?"
                        + " WHERE refund_id = ? AND coupon_id = ?",
                status, replacementCouponId, detail, refundId, couponId);
    }

    @Override
    public List<CouponCompensationIntent> pendingCouponCompensationsFor(long refundId) {
        return pendingCouponCompensations("WHERE refund_id = ? AND status = 'PENDING' ORDER BY coupon_id",
                refundId);
    }

    @Override
    public List<CouponCompensationIntent> pendingCouponCompensations(int limit) {
        int capped = Math.max(1, Math.min(limit, 500));
        return jdbc.query("SELECT refund_id, checkout_id, coupon_id, frozen_compensable, full_refund"
                        + " FROM after_sale_coupon_compensation WHERE status = 'PENDING'"
                        + " ORDER BY created_at ASC, refund_id ASC, coupon_id ASC LIMIT ?",
                (rs, rowNum) -> new CouponCompensationIntent(rs.getLong("refund_id"),
                        rs.getLong("checkout_id"), rs.getLong("coupon_id"),
                        rs.getBoolean("frozen_compensable"), rs.getBoolean("full_refund")),
                capped);
    }

    private List<CouponCompensationIntent> pendingCouponCompensations(String where, long refundId) {
        return jdbc.query("SELECT refund_id, checkout_id, coupon_id, frozen_compensable, full_refund"
                        + " FROM after_sale_coupon_compensation " + where,
                (rs, rowNum) -> new CouponCompensationIntent(rs.getLong("refund_id"),
                        rs.getLong("checkout_id"), rs.getLong("coupon_id"),
                        rs.getBoolean("frozen_compensable"), rs.getBoolean("full_refund")),
                refundId);
    }

    /** Seeds a line's budget from its paid snapshot; called by confirm. */
    public void seedBudget(long lineId, int lineQuantity, long linePaidCents) {
        jdbc.update("INSERT INTO after_sale_budget (line_id, line_quantity, line_paid_cents)"
                        + " VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE line_quantity = VALUES(line_quantity),"
                        + " line_paid_cents = VALUES(line_paid_cents)",
                lineId, lineQuantity, linePaidCents);
    }

    /** Test hook: the budget row. */
    public Budget budget(long lineId) {
        return jdbc.queryForObject(
                "SELECT line_quantity, line_paid_cents, reserved_units, refunded_units"
                        + " FROM after_sale_budget WHERE line_id = ?",
                (rs, rowNum) -> new Budget(rs.getInt("line_quantity"), rs.getLong("line_paid_cents"),
                        rs.getInt("reserved_units"), rs.getInt("refunded_units")),
                lineId);
    }

    /** Test hook: every refund intent recorded for a request. */
    public List<String> refundRefs(long requestId) {
        return jdbc.query("SELECT refund_ref FROM after_sale_refund WHERE request_id = ?",
                (rs, rowNum) -> rs.getString("refund_ref"), requestId);
    }

    /** Records the channel submission; idempotent on the stable reference. */
    public void recordRefundSubmission(long requestId, String refundRef, long amountCents, String status) {
        jdbc.update("INSERT INTO after_sale_refund (request_id, refund_ref, amount_cents, status, attempts)"
                        + " VALUES (?, ?, ?, ?, 1) ON DUPLICATE KEY UPDATE status = VALUES(status),"
                        + " attempts = attempts + 1",
                requestId, refundRef, amountCents, status);
    }

    /** The budget row as the store sees it. */
    public record Budget(int lineQuantity, long linePaidCents, int reservedUnits, int refundedUnits) {
    }
}
