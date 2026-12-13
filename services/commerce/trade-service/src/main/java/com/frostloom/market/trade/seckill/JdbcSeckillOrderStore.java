package com.frostloom.market.trade.seckill;

import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import com.frostloom.market.trade.messaging.outbox.OutboxPublisher;
import java.sql.PreparedStatement;
import java.sql.Statement;
import java.sql.Timestamp;
import java.time.Duration;
import java.time.Instant;
import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.Optional;
import java.util.Base64;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * JDBC persistence for the seckill boundary.
 *
 * <p>The allocation's {@code held} counter is moved by a conditional update, so
 * two concurrent commands for the last unit cannot both take it. The
 * reservation insert is guarded by its unique key: the loser of a concurrent
 * redelivery reads back the winner's order rather than failing the caller's
 * retry.
 *
 * <p>Releasing a reservation is one transaction that flips the flag, decrements
 * {@code held} and increments {@code returned}. The flag's condition is what
 * makes a second release a no-op instead of a second credit. The campaign end
 * returns the still-sellable remainder to the ordinary ledger along the
 * allocation, so the conservation sum still holds.
 */
public final class JdbcSeckillOrderStore implements SeckillOrderRepository,
        SeckillPaymentRepository, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;

    public JdbcSeckillOrderStore(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcSeckillOrderStore(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.transaction = new TransactionTemplate(new DataSourceTransactionManager(dataSource));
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
    public Optional<Allocation> findAllocation(long allocationId) {
        List<Allocation> rows = jdbc.query(
                "SELECT id, sku_id, quantity, held, activity_id FROM inventory_allocation"
                        + " WHERE id = ?",
                (rs, rowNum) -> new Allocation(rs.getLong("id"), rs.getLong("sku_id"),
                        rs.getLong("quantity"), rs.getLong("held"),
                        rs.getObject("activity_id") == null ? 0 : rs.getLong("activity_id")),
                allocationId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<Long> findOrder(String reservationId) {
        List<Long> ids = jdbc.query(
                "SELECT order_id FROM seckill_reservation WHERE reservation_id = ?",
                (rs, rowNum) -> rs.getLong("order_id"), reservationId);
        return ids.stream().findFirst();
    }

    @Override
    public Optional<Long> allocationOf(String reservationId) {
        List<Long> ids = jdbc.query(
                "SELECT allocation_id FROM seckill_reservation WHERE reservation_id = ?",
                (rs, rowNum) -> rs.getLong("allocation_id"), reservationId);
        return ids.stream().findFirst();
    }

    @Override
    public long quantityOf(String reservationId) {
        Long quantity = jdbc.queryForObject(
                "SELECT quantity FROM seckill_reservation WHERE reservation_id = ?",
                Long.class, reservationId);
        return quantity == null ? 0 : quantity;
    }

    /**
     * Takes the allocation's stock and inserts the reservation atomically.
     *
     * <p>The reserve is the allocation's own conditional update, so two
     * concurrent commands for the last unit cannot both match. The insert
     * follows in the same transaction: a duplicate key is the other delivery of
     * this same reservation winning the race, and rolling back takes this
     * transaction's reserve with it, so the allocation never ends up holding a
     * unit no order owns. The snapshot is written from Go's accepted facts, not
     * re-read from the campaign, so a later edit cannot change what was sold.
     */
    @Override
    public long reserveAndInsert(String reservationId, long allocationId, long quantity,
            long seckillPriceCents, long ordinaryPriceCents, long promotionVersion,
            long acceptedAtMillis) {
        return reserveAndInsert(reservationId, allocationId,
                new SeckillReservationSnapshot(1, 1, seckillPriceCents, ordinaryPriceCents,
                        0, 0, 1, quantity,
                        acceptedAtMillis, acceptedAtMillis + 1, acceptedAtMillis,
                        promotionVersion));
    }

    @Override
    public long reserveAndInsert(String reservationId, long allocationId,
            SeckillReservationSnapshot snapshot) {
        return reserveAndInsert(reservationId, 0, allocationId, snapshot);
    }

    @Override
    public long reserveAndInsert(String reservationId, long tenantId, long allocationId,
            SeckillReservationSnapshot snapshot) {
        return transaction.execute(status -> {
            int taken = jdbc.update(
                    "UPDATE inventory_allocation SET held = held + ?"
                            + " WHERE id = ? AND closed = 0"
                            + " AND quantity - sold - refunded - held >= ?",
                    snapshot.quantity(), allocationId, snapshot.quantity());
            if (taken == 0) {
                throw new SeckillConflictException("allocation " + allocationId
                        + " has no stock left for reservation " + reservationId);
            }
            KeyHolder keys = new GeneratedKeyHolder();
            try {
                jdbc.update(connection -> {
                    PreparedStatement statement = connection.prepareStatement(
                            "INSERT INTO seckill_reservation (reservation_id, allocation_id,"
                                    + " tenant_id, activity_id, sku_id, quantity,"
                                    + " seckill_price_cent,"
                                    + " ordinary_price_cent, face_value_cent, bonus_cent,"
                                    + " item_type, promotion_version, accepted_at_ms, status)"
                                    + " SELECT ?, a.id, ?, a.activity_id, a.sku_id, ?, ?, ?, ?, ?"
                                    + ", ?, ?, ?, 'PENDING_PAYMENT'"
                                    + " FROM inventory_allocation a WHERE a.id = ?",
                            Statement.RETURN_GENERATED_KEYS);
                    statement.setString(1, reservationId);
                    statement.setLong(2, tenantId);
                    statement.setLong(3, snapshot.quantity());
                    statement.setLong(4, snapshot.seckillPriceCents());
                    statement.setLong(5, snapshot.ordinaryPriceCents());
                    statement.setLong(6, snapshot.faceValueCents());
                    statement.setLong(7, snapshot.bonusCents());
                    statement.setInt(8, snapshot.itemType());
                    statement.setLong(9, snapshot.promotionVersion());
                    statement.setLong(10, snapshot.acceptedAtMillis());
                    statement.setLong(11, allocationId);
                    return statement;
                }, keys);
            } catch (DuplicateKeyException concurrentReplay) {
                // The other delivery of this reservation won. Undo our reserve
                // with the insert, then read the winner's order.
                status.setRollbackOnly();
                return findOrder(reservationId)
                        .orElseThrow(() -> new SeckillConflictException(
                                "a duplicate reservation with no original row"));
            }
            return keys.getKey().longValue();
        });
    }

    /**
     * Marks a reservation released and returns its unit to the allocation.
     *
     * <p>The {@code released = 0} condition is the deduplicator: a second
     * release matches no row and returns false without touching the counters.
     */
    @Override
    public boolean markReleased(String reservationId, long allocationId, long quantity) {
        return Boolean.TRUE.equals(transaction.execute(status -> {
            int flipped = jdbc.update(
                    "UPDATE seckill_reservation SET released = 1,"
                            + " released_at = CURRENT_TIMESTAMP, status = 'CLOSED',"
                            + " closed_at = CURRENT_TIMESTAMP, closed_reason = 'released'"
                            + " WHERE reservation_id = ? AND released = 0"
                            + " AND status = 'PENDING_PAYMENT'",
                    reservationId);
            if (flipped == 0) {
                return false;
            }
            int moved = jdbc.update(
                    "UPDATE inventory_allocation SET held = held - ?, returned = returned + ?"
                            + " WHERE id = ? AND held >= ?",
                    quantity, quantity, allocationId, quantity);
            if (moved == 0) {
                throw new IllegalStateException("allocation " + allocationId
                        + " does not hold " + quantity + " for " + reservationId);
            }
            AllocationEnd end = jdbc.queryForObject(
                    "SELECT closed, sku_id FROM inventory_allocation WHERE id = ?",
                    (rs, rowNum) -> new AllocationEnd(rs.getBoolean("closed"), rs.getLong("sku_id")),
                    allocationId);
            if (end != null && end.closed()) {
                int ledger = jdbc.update("UPDATE inventory_ledger SET"
                                + " seckill_allocated = seckill_allocated - ?,"
                                + " ordinary_available = ordinary_available + ?,"
                                + " returned = returned + ?"
                                + " WHERE sku_id = ? AND seckill_allocated >= ?",
                        quantity, quantity, quantity, end.skuId(), quantity);
                if (ledger != 1) {
                    throw new IllegalStateException("closed allocation " + allocationId
                            + " cannot return its held unit to ordinary stock");
                }
            }
            return true;
        }));
    }

    @Override
    public boolean isReleased(String reservationId) {
        List<Boolean> rows = jdbc.query(
                "SELECT released FROM seckill_reservation WHERE reservation_id = ?",
                (rs, rowNum) -> rs.getBoolean("released"), reservationId);
        // An unknown reservation is not released; it never held stock.
        return !rows.isEmpty() && rows.get(0);
    }

    @Override
    public Optional<SeckillOrderState> findState(String reservationId) {
        List<SeckillOrderState> rows = jdbc.query(
                "SELECT reservation_id, status, closed_reason, created_at"
                        + ", (SELECT state FROM fulfillment_task f"
                        + " WHERE f.order_id = r.order_id LIMIT 1) AS fulfillment_state"
                        + " FROM seckill_reservation r WHERE reservation_id = ?",
                (rs, rowNum) -> new SeckillOrderState(
                        rs.getString("reservation_id"),
                        "PAID".equals(rs.getString("status"))
                                && isFulfilled(rs.getString("fulfillment_state"))
                                ? "fulfilled" : switch (rs.getString("status")) {
                            case "PAID" -> "paid";
                            case "CLOSED" -> "closed";
                            case "REFUNDING" -> "refunding";
                            case "REFUNDED" -> "refunded";
                            default -> "created";
                        },
                        rs.getString("closed_reason"),
                        rs.getTimestamp("created_at").toInstant(), 3),
                reservationId);
        return rows.stream().findFirst();
    }

    @Override
    public boolean expireIfDue(String reservationId, Duration timeout) {
        return Boolean.TRUE.equals(transaction.execute(status -> {
            List<ExpiryRow> rows = jdbc.query(
                    "SELECT allocation_id, quantity, released, status"
                            + " FROM seckill_reservation WHERE reservation_id = ? FOR UPDATE",
                    (rs, rowNum) -> new ExpiryRow(rs.getLong("allocation_id"),
                            rs.getLong("quantity"), rs.getBoolean("released"),
                            rs.getString("status")),
                    reservationId);
            if (rows.isEmpty()) {
                return false;
            }
            ExpiryRow row = rows.get(0);
            if ("CLOSED".equals(row.status())) {
                return true;
            }
            if ("PAID".equals(row.status())) {
                return false;
            }
            int flipped = jdbc.update(
                    "UPDATE seckill_reservation SET released = 1,"
                            + " released_at = CURRENT_TIMESTAMP, status = 'CLOSED',"
                            + " closed_at = CURRENT_TIMESTAMP, closed_reason = 'timeout'"
                            + " WHERE reservation_id = ? AND released = 0 AND status = 'PENDING_PAYMENT'"
                            + " AND DATE_ADD(created_at, INTERVAL ? SECOND) <= CURRENT_TIMESTAMP",
                    reservationId, timeout.toSeconds());
            if (flipped == 0) {
                return false;
            }
            int moved = jdbc.update(
                    "UPDATE inventory_allocation SET held = held - ?,"
                            + " returned = returned + ? WHERE id = ? AND held >= ?",
                    row.quantity(), row.quantity(), row.allocationId(), row.quantity());
            if (moved != 1) {
                throw new IllegalStateException("allocation " + row.allocationId()
                        + " does not hold the expired reservation quantity");
            }
            jdbc.update("UPDATE seckill_payment_attempt SET status = 'FAILED'"
                    + " WHERE order_id = (SELECT order_id FROM seckill_reservation"
                    + " WHERE reservation_id = ?) AND status = 'PENDING'", reservationId);
            return true;
        }));
    }

    /**
     * Returns the still-sellable remainder to the ordinary ledger.
     *
     * <p>The allocation row is locked first, so a concurrent reserve either
     * lands before the remainder is counted or waits and then finds nothing.
     */
    @Override
    public long returnRemainder(long allocationId) {
        return transaction.execute(status -> {
            List<long[]> rows = jdbc.query(
                    "SELECT quantity - held - sold - refunded AS remaining, sku_id, closed"
                            + " FROM inventory_allocation WHERE id = ? FOR UPDATE",
                    (rs, rowNum) -> new long[] {rs.getLong("remaining"), rs.getLong("sku_id"),
                            rs.getBoolean("closed") ? 1 : 0},
                    allocationId);
            if (rows.isEmpty()) {
                throw new IllegalStateException("no allocation " + allocationId);
            }
            long remaining = rows.get(0)[0];
            long skuId = rows.get(0)[1];
            if (rows.get(0)[2] == 1) {
                return 0L;
            }
            if (remaining <= 0) {
                jdbc.update("UPDATE inventory_allocation SET closed = 1 WHERE id = ?",
                        allocationId);
                return 0L;
            }
            jdbc.update("UPDATE inventory_allocation SET returned = returned + ?, closed = 1"
                    + " WHERE id = ?", remaining, allocationId);
            jdbc.update("UPDATE inventory_ledger SET ordinary_available = ordinary_available + ?,"
                            + " seckill_allocated = seckill_allocated - ?, returned = returned + ?"
                            + " WHERE sku_id = ?",
                    remaining, remaining, remaining, skuId);
            return remaining;
        });
    }

    // ---- SeckillPaymentRepository ----

    @Override
    public Optional<SeckillPaymentOrder> findPaymentOrder(String reservationId) {
        return queryPaymentOrder(reservationId, false);
    }

    @Override
    public SeckillOrderPage listOrders(long tenantId, String cursor, int limit) {
        CursorPosition position = decodeCursor(cursor);
        String sql = "SELECT r.order_id, r.reservation_id, r.tenant_id, r.allocation_id, r.sku_id,"
                + " r.quantity, r.seckill_price_cent, r.face_value_cent, r.bonus_cent,"
                + " r.item_type, r.status, r.released, r.created_at, r.paid_at,"
                + " r.closed_reason, f.state AS fulfillment_state, f.updated_at AS fulfilled_at"
                + " FROM seckill_reservation r"
                + " LEFT JOIN fulfillment_task f ON f.order_id = r.order_id"
                + " WHERE r.tenant_id = ?"
                + (position == null ? "" : " AND (r.created_at < ? OR"
                        + " (r.created_at = ? AND r.order_id < ?))")
                + " ORDER BY r.created_at DESC, r.order_id DESC LIMIT ?";
        Object[] args;
        if (position == null) {
            args = new Object[] {tenantId, limit + 1};
        } else {
            Timestamp at = Timestamp.from(Instant.ofEpochMilli(position.createdAtMillis()));
            args = new Object[] {tenantId, at, at, position.orderId(), limit + 1};
        }
        List<SeckillPaymentOrder> rows = jdbc.query(sql,
                (rs, rowNum) -> new SeckillPaymentOrder(rs.getLong("order_id"),
                        rs.getString("reservation_id"), rs.getLong("tenant_id"),
                        rs.getLong("allocation_id"), rs.getLong("sku_id"),
                        rs.getLong("quantity"), rs.getLong("seckill_price_cent"),
                        rs.getLong("face_value_cent"), rs.getLong("bonus_cent"),
                        rs.getInt("item_type"), rs.getString("status"), rs.getBoolean("released"),
                        rs.getTimestamp("created_at").toInstant(),
                        rs.getTimestamp("paid_at") == null ? null
                                : rs.getTimestamp("paid_at").toInstant(),
                        rs.getString("closed_reason"), rs.getString("fulfillment_state"),
                        rs.getTimestamp("fulfilled_at") == null ? null
                                : rs.getTimestamp("fulfilled_at").toInstant()),
                args);
        boolean hasMore = rows.size() > limit;
        if (hasMore) {
            rows = rows.subList(0, limit);
        }
        String next = hasMore ? rows.get(rows.size() - 1).cursor() : "";
        return new SeckillOrderPage(rows, next, hasMore);
    }

    @Override
    public Optional<SeckillPaymentAttempt> findPaymentAttempt(String reservationId) {
        List<SeckillPaymentAttempt> rows = jdbc.query(
                "SELECT p.id, p.order_id, p.provider_trade_no, p.provider, p.amount_cents,"
                        + " p.status, p.signature_verified"
                        + " FROM seckill_payment_attempt p"
                        + " JOIN seckill_reservation r ON r.order_id = p.order_id"
                        + " WHERE r.reservation_id = ?",
                (rs, rowNum) -> new SeckillPaymentAttempt(rs.getLong("id"),
                        rs.getLong("order_id"), rs.getString("provider_trade_no"),
                        rs.getString("provider"), rs.getLong("amount_cents"),
                        rs.getString("status"), rs.getBoolean("signature_verified")),
                reservationId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<SeckillRefund> findRefund(String reservationId) {
        List<SeckillRefund> rows = jdbc.query(
                "SELECT rf.id, rf.order_id, rf.refund_ref, rf.amount_cents, rf.status"
                        + " FROM seckill_refund rf JOIN seckill_reservation r"
                        + " ON r.order_id = rf.order_id WHERE r.reservation_id = ?",
                (rs, rowNum) -> new SeckillRefund(rs.getLong("id"), rs.getLong("order_id"),
                        rs.getString("refund_ref"), rs.getLong("amount_cents"),
                        rs.getString("status")),
                reservationId);
        return rows.stream().findFirst();
    }

    @Override
    public SeckillPaymentStart beginPayment(String reservationId, long tenantId, String provider,
            long amountCents) {
        if (provider == null || provider.isBlank()) {
            throw new IllegalArgumentException("provider must not be blank");
        }
        return transaction.execute(status -> {
            SeckillPaymentOrder order = queryPaymentOrder(reservationId, true)
                    .orElseThrow(() -> new IllegalArgumentException(
                            "no seckill reservation " + reservationId));
            requirePayable(order, tenantId, amountCents);
            Optional<SeckillPaymentAttempt> existing = lockPaymentAttempt(order.orderId());
            if (existing.isPresent()) {
                SeckillPaymentAttempt attempt = existing.get();
                if (!provider.equals(attempt.provider()) || amountCents != attempt.amountCents()) {
                    throw new IllegalStateException(
                            "the reservation already has a different payment attempt");
                }
                return new SeckillPaymentStart(attempt.tradeNo(), true, attempt.amountCents());
            }
            String tradeNo = "SPAY-" + order.orderId();
            jdbc.update("INSERT INTO seckill_payment_attempt"
                            + " (order_id, tenant_id, provider, provider_trade_no, amount_cents,"
                            + " status, signature_verified)"
                            + " VALUES (?, ?, ?, ?, ?, 'PENDING', FALSE)",
                    order.orderId(), tenantId, provider, tradeNo, amountCents);
            return new SeckillPaymentStart(tradeNo, false, amountCents);
        });
    }

    @Override
    public SeckillPaymentResult settlePayment(String reservationId, String provider,
            String providerTradeNo, long amountCents, boolean signatureVerified,
            Instant paidAt) {
        return transaction.execute(status -> {
            SeckillPaymentOrder order = queryPaymentOrder(reservationId, true)
                    .orElseThrow(() -> new IllegalArgumentException(
                            "no seckill reservation " + reservationId));
            SeckillPaymentAttempt attempt = lockPaymentAttempt(order.orderId())
                    .orElseThrow(() -> new IllegalStateException(
                            "reservation " + reservationId + " has no payment attempt"));
            if (!provider.equals(attempt.provider())
                    || !providerTradeNo.equals(attempt.tradeNo())
                    || amountCents != attempt.amountCents()) {
                throw new IllegalArgumentException(
                        "callback does not match the stored seckill payment");
            }
            if ("SUCCEEDED".equals(attempt.status())) {
                return resultFor(order);
            }
            jdbc.update("UPDATE seckill_payment_attempt SET status = 'SUCCEEDED',"
                            + " signature_verified = ? WHERE id = ?",
                    signatureVerified, attempt.attemptId());
            if ("CLOSED".equals(order.status())) {
                enqueue(OutboxPublisher.seckillRefundRequired(order.orderId(),
                        order.reservationId()));
                return new SeckillPaymentResult("closed", "pending");
            }
            if (!"PENDING_PAYMENT".equals(order.status())) {
                throw new IllegalStateException("reservation " + reservationId
                        + " is not payable from " + order.status());
            }
            int paid = jdbc.update("UPDATE seckill_reservation SET status = 'PAID', paid_at = ?"
                            + " WHERE order_id = ? AND status = 'PENDING_PAYMENT' AND released = 0",
                    Timestamp.from(paidAt), order.orderId());
            if (paid != 1) {
                throw new IllegalStateException("reservation " + reservationId
                        + " moved while settling");
            }
            int moved = jdbc.update("UPDATE inventory_allocation SET held = held - ?,"
                            + " sold = sold + ? WHERE id = ? AND held >= ?",
                    order.quantity(), order.quantity(), order.allocationId(), order.quantity());
            if (moved != 1) {
                throw new IllegalStateException("allocation " + order.allocationId()
                        + " does not hold the paid reservation quantity");
            }
            int ledger = jdbc.update("UPDATE inventory_ledger SET"
                            + " seckill_allocated = seckill_allocated - ?, sold = sold + ?"
                            + " WHERE sku_id = ? AND seckill_allocated >= ?",
                    order.quantity(), order.quantity(), order.skuId(), order.quantity());
            if (ledger != 1) {
                throw new IllegalStateException("ledger " + order.skuId()
                        + " cannot move the paid reservation unit");
            }
            scheduleFulfillment(order);
            enqueue(OutboxPublisher.seckillFulfillmentDue(order.orderId(),
                    order.reservationId()));
            return new SeckillPaymentResult("paid", "");
        });
    }

    @Override
    public void failPayment(String reservationId, String providerTradeNo,
            boolean signatureVerified) {
        jdbc.update("UPDATE seckill_payment_attempt p"
                        + " JOIN seckill_reservation r ON r.order_id = p.order_id"
                        + " SET p.status = 'FAILED', p.signature_verified = ?"
                        + " WHERE r.reservation_id = ? AND p.provider_trade_no = ?"
                        + " AND p.status = 'PENDING'",
                signatureVerified, reservationId, providerTradeNo);
    }

    @Override
    public SeckillRefundResult requestRefund(String reservationId, long tenantId) {
        return transaction.execute(status -> {
            SeckillPaymentOrder order = queryPaymentOrder(reservationId, true)
                    .orElseThrow(() -> new IllegalArgumentException(
                            "no seckill reservation " + reservationId));
            if (order.tenantId() != tenantId) {
                throw new IllegalStateException("reservation " + reservationId
                        + " does not belong to tenant " + tenantId);
            }
            if ("REFUNDING".equals(order.status()) || "REFUNDED".equals(order.status())) {
                SeckillRefund existing = lockRefund(order.orderId())
                        .orElseThrow(() -> new IllegalStateException(
                                "refund state without a refund intent"));
                return new SeckillRefundResult(
                        "REFUNDED".equals(order.status()) ? "refunded" : "refunding",
                        existing.amountCents());
            }
            if (!"PAID".equals(order.status())) {
                throw new IllegalStateException(
                        "only a paid seckill order can be refunded");
            }
            if (!"READY".equals(order.fulfillmentState())) {
                throw new IllegalStateException(
                        "fulfilment is already " + order.fulfillmentState()
                                + "; automatic refund is unsafe");
            }
            int cancelled = jdbc.update(
                    "UPDATE fulfillment_task SET state = 'CANCELLED',"
                            + " lease_owner = NULL, lease_until = NULL,"
                            + " last_error = 'refund requested', version = version + 1"
                            + " WHERE order_id = ? AND state = 'READY'",
                    order.orderId());
            if (cancelled != 1) {
                throw new IllegalStateException("fulfilment moved before it could be cancelled");
            }
            int refunding = jdbc.update(
                    "UPDATE seckill_reservation SET status = 'REFUNDING'"
                            + " WHERE order_id = ? AND status = 'PAID'",
                    order.orderId());
            if (refunding != 1) {
                throw new IllegalStateException("reservation moved before it could be refunded");
            }
            String refundRef = "seckill-refund:" + order.orderId();
            jdbc.update("INSERT INTO seckill_refund"
                            + " (order_id, refund_ref, amount_cents, status)"
                            + " VALUES (?, ?, ?, 'REQUESTED')",
                    order.orderId(), refundRef, order.payableCents());
            enqueue(OutboxPublisher.seckillRefundRequested(order.orderId(),
                    order.reservationId(), refundRef, order.payableCents()));
            return new SeckillRefundResult("refunding", order.payableCents());
        });
    }

    private Optional<SeckillPaymentOrder> queryPaymentOrder(String reservationId, boolean lock) {
        List<SeckillPaymentOrder> rows = jdbc.query(
                "SELECT r.order_id, r.reservation_id, r.tenant_id, r.allocation_id, r.sku_id,"
                        + " r.quantity, r.seckill_price_cent, r.face_value_cent, r.bonus_cent,"
                        + " r.item_type, r.status, r.released, r.created_at, r.paid_at,"
                        + " r.closed_reason, f.state AS fulfillment_state,"
                        + " f.updated_at AS fulfilled_at"
                        + " FROM seckill_reservation r"
                        + " LEFT JOIN fulfillment_task f ON f.order_id = r.order_id"
                        + " WHERE r.reservation_id = ?"
                        + (lock ? " FOR UPDATE" : ""),
                (rs, rowNum) -> new SeckillPaymentOrder(rs.getLong("order_id"),
                        rs.getString("reservation_id"), rs.getLong("tenant_id"),
                        rs.getLong("allocation_id"), rs.getLong("sku_id"),
                        rs.getLong("quantity"), rs.getLong("seckill_price_cent"),
                        rs.getLong("face_value_cent"), rs.getLong("bonus_cent"),
                        rs.getInt("item_type"), rs.getString("status"), rs.getBoolean("released"),
                        rs.getTimestamp("created_at").toInstant(),
                        rs.getTimestamp("paid_at") == null ? null
                                : rs.getTimestamp("paid_at").toInstant(),
                        rs.getString("closed_reason"), rs.getString("fulfillment_state"),
                        rs.getTimestamp("fulfilled_at") == null ? null
                                : rs.getTimestamp("fulfilled_at").toInstant()),
                reservationId);
        return rows.stream().findFirst();
    }

    private Optional<SeckillPaymentAttempt> lockPaymentAttempt(long orderId) {
        List<SeckillPaymentAttempt> rows = jdbc.query(
                "SELECT id, order_id, provider_trade_no, provider, amount_cents, status,"
                        + " signature_verified FROM seckill_payment_attempt"
                        + " WHERE order_id = ? FOR UPDATE",
                (rs, rowNum) -> new SeckillPaymentAttempt(rs.getLong("id"),
                        rs.getLong("order_id"), rs.getString("provider_trade_no"),
                        rs.getString("provider"), rs.getLong("amount_cents"),
                        rs.getString("status"), rs.getBoolean("signature_verified")),
                orderId);
        return rows.stream().findFirst();
    }

    private Optional<SeckillRefund> lockRefund(long orderId) {
        List<SeckillRefund> rows = jdbc.query(
                "SELECT id, order_id, refund_ref, amount_cents, status"
                        + " FROM seckill_refund WHERE order_id = ? FOR UPDATE",
                (rs, rowNum) -> new SeckillRefund(rs.getLong("id"), rs.getLong("order_id"),
                        rs.getString("refund_ref"), rs.getLong("amount_cents"),
                        rs.getString("status")),
                orderId);
        return rows.stream().findFirst();
    }

    private static void requirePayable(SeckillPaymentOrder order, long tenantId,
            long amountCents) {
        if (order.tenantId() != tenantId) {
            throw new IllegalStateException("reservation " + order.reservationId()
                    + " does not belong to tenant " + tenantId);
        }
        if (!"PENDING_PAYMENT".equals(order.status()) || order.released()) {
            throw new IllegalStateException(
                    "reservation " + order.reservationId() + " is no longer awaiting payment");
        }
        if (order.payableCents() != amountCents) {
            throw new IllegalArgumentException("payment amount " + amountCents
                    + " does not match reservation amount " + order.payableCents());
        }
    }

    private static boolean isFulfilled(String state) {
        return "SHIPPED".equals(state) || "DELIVERED".equals(state);
    }

    private static CursorPosition decodeCursor(String cursor) {
        if (cursor == null || cursor.isBlank()) {
            return null;
        }
        try {
            String raw = new String(Base64.getUrlDecoder().decode(cursor), StandardCharsets.UTF_8);
            String[] parts = raw.split(":", -1);
            if (parts.length != 2) {
                throw new IllegalArgumentException("cursor must contain time and order id");
            }
            long at = Long.parseLong(parts[0]);
            long orderId = Long.parseLong(parts[1]);
            if (at < 0 || orderId <= 0) {
                throw new IllegalArgumentException("cursor position must be positive");
            }
            return new CursorPosition(at, orderId);
        } catch (RuntimeException malformed) {
            throw new IllegalArgumentException("invalid seckill order cursor", malformed);
        }
    }

    private static SeckillPaymentResult resultFor(SeckillPaymentOrder order) {
        return switch (order.status()) {
            case "PAID" -> new SeckillPaymentResult("paid", "");
            case "CLOSED" -> new SeckillPaymentResult("closed", "pending");
            default -> throw new IllegalStateException(
                    "a succeeded payment is attached to a non-terminal reservation");
        };
    }

    private void scheduleFulfillment(SeckillPaymentOrder order) {
        String kind = order.itemType() == 2 ? "AI_CREDIT" : "PHYSICAL";
        long amount = order.itemType() == 2
                ? Math.addExact(order.faceValueCents(), order.bonusCents()) : 0L;
        long tenant = order.itemType() == 2 ? order.tenantId() : 0L;
        jdbc.update("INSERT INTO fulfillment_task"
                        + " (group_id, order_id, line_id, kind, quantity, amount_cents, plan_id,"
                        + " tenant_id, state, attempts, version)"
                        + " VALUES (?, ?, 1, ?, ?, ?, 0, ?, 'READY', 0, 0)"
                        + " ON DUPLICATE KEY UPDATE group_id = VALUES(group_id)",
                order.orderId(), order.orderId(), kind, order.quantity(), amount, tenant);
    }

    private void enqueue(OutboxEvent event) {
        try {
            jdbc.update("INSERT INTO outbox_event"
                            + " (event_id, event_type, aggregate_id, payload, status, attempts)"
                            + " VALUES (?, ?, ?, ?, 'PENDING', 0)",
                    event.eventId(), event.eventType(), event.aggregateId(), event.payload());
        } catch (DuplicateKeyException sameEvent) {
            // The stable event id means this is the same durable intent.
        }
    }

    /** Binds a campaign to an allocation the ledger created. */
    public void setActivity(long allocationId, long activityId) {
        jdbc.update("UPDATE inventory_allocation SET activity_id = ? WHERE id = ?",
                activityId, allocationId);
    }

    /** Test hook: the allocation's held count. */
    public long held(long allocationId) {
        Long held = jdbc.queryForObject(
                "SELECT held FROM inventory_allocation WHERE id = ?", Long.class, allocationId);
        return held == null ? 0 : held;
    }

    /** Test hook: the allocation's returned count. */
    public long returned(long allocationId) {
        Long returned = jdbc.queryForObject(
                "SELECT returned FROM inventory_allocation WHERE id = ?", Long.class, allocationId);
        return returned == null ? 0 : returned;
    }

    private record ExpiryRow(long allocationId, long quantity, boolean released, String status) {
    }

    private record AllocationEnd(boolean closed, long skuId) {
    }

    private record CursorPosition(long createdAtMillis, long orderId) {
    }
}
