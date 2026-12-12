package com.frostloom.market.trade.seckill;

import java.sql.Timestamp;
import java.time.Instant;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.transaction.support.TransactionTemplate;

/** JDBC refund tasks and their stock completion transaction. */
public final class JdbcSeckillRefundStore implements SeckillRefundRepository, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;

    public JdbcSeckillRefundStore(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcSeckillRefundStore(DataSource dataSource) {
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
    }

    @Override
    public List<SeckillRefundTask> due(Instant now, int limit) {
        return jdbc.query(
                "SELECT rf.id, rf.order_id, r.reservation_id, r.allocation_id, r.sku_id,"
                        + " r.quantity, rf.amount_cents, rf.refund_ref, rf.status, rf.attempts,"
                        + " rf.next_run_at"
                        + " FROM seckill_refund rf"
                        + " JOIN seckill_reservation r ON r.order_id = rf.order_id"
                        + " WHERE rf.status IN ('REQUESTED', 'UNKNOWN') AND rf.next_run_at <= ?"
                        + " AND (rf.lease_until IS NULL OR rf.lease_until <= ?)"
                        + " ORDER BY rf.next_run_at, rf.id LIMIT ?",
                (rs, rowNum) -> new SeckillRefundTask(rs.getLong("id"),
                        rs.getLong("order_id"), rs.getString("reservation_id"),
                        rs.getLong("allocation_id"), rs.getLong("sku_id"),
                        rs.getLong("quantity"), rs.getLong("amount_cents"),
                        rs.getString("refund_ref"), rs.getString("status"),
                        rs.getInt("attempts"), rs.getTimestamp("next_run_at").toInstant()),
                Timestamp.from(now), Timestamp.from(now), limit);
    }

    @Override
    public boolean claim(long refundId, String worker, Instant now, Instant leaseUntil) {
        return jdbc.update(
                "UPDATE seckill_refund SET lease_owner = ?, lease_until = ?"
                        + " WHERE id = ? AND status IN ('REQUESTED', 'UNKNOWN')"
                        + " AND next_run_at <= ?"
                        + " AND (lease_until IS NULL OR lease_until <= ?)",
                worker, Timestamp.from(leaseUntil), refundId, Timestamp.from(now),
                Timestamp.from(now)) == 1;
    }

    @Override
    public void complete(long refundId, String worker, Instant now) {
        transaction.executeWithoutResult(status -> {
            RefundRow refund = lock(refundId);
            if ("SUCCEEDED".equals(refund.status())) {
                return;
            }
            if (!worker.equals(refund.leaseOwner())) {
                throw new IllegalStateException("refund " + refundId + " lease was lost");
            }
            int moved = jdbc.update(
                    "UPDATE seckill_refund SET status = 'SUCCEEDED', refunded_at = ?,"
                            + " lease_owner = NULL, lease_until = NULL, last_error = NULL"
                            + " WHERE id = ? AND lease_owner = ?",
                    Timestamp.from(now), refundId, worker);
            if (moved != 1) {
                throw new IllegalStateException("refund " + refundId + " lease was lost");
            }
            int order = jdbc.update(
                    "UPDATE seckill_reservation SET status = 'REFUNDED', refunded_at = ?"
                            + " WHERE order_id = ? AND status = 'REFUNDING'",
                    Timestamp.from(now), refund.orderId());
            if (order != 1) {
                throw new IllegalStateException("reservation moved before refund completion");
            }
            int allocation = jdbc.update(
                    "UPDATE inventory_allocation SET sold = sold - ?,"
                            + " refunded = refunded + ?"
                            + " WHERE id = ? AND sold >= ?",
                    refund.quantity(), refund.quantity(), refund.allocationId(),
                    refund.quantity());
            if (allocation != 1) {
                throw new IllegalStateException("allocation lost the refunded sale");
            }
            int ledger = jdbc.update(
                    "UPDATE inventory_ledger SET sold = sold - ?,"
                            + " ordinary_available = ordinary_available + ?,"
                            + " returned = returned + ?"
                            + " WHERE sku_id = ? AND sold >= ?",
                    refund.quantity(), refund.quantity(), refund.quantity(),
                    refund.skuId(), refund.quantity());
            if (ledger != 1) {
                throw new IllegalStateException("inventory ledger lost the refunded sale");
            }
        });
    }

    @Override
    public void reschedule(SeckillRefundTask task, String worker, String reason, Instant now,
            Instant nextRunAt) {
        int moved = jdbc.update(
                "UPDATE seckill_refund SET status = 'UNKNOWN', attempts = attempts + 1,"
                        + " next_run_at = ?, last_error = ?, lease_owner = NULL, lease_until = NULL"
                        + " WHERE id = ? AND lease_owner = ?",
                Timestamp.from(nextRunAt), truncate(reason), task.refundId(), worker);
        if (moved != 1) {
            throw new IllegalStateException("refund " + task.refundId() + " lease was lost");
        }
    }

    @Override
    public void fail(SeckillRefundTask task, String worker, String reason, Instant now) {
        int moved = jdbc.update(
                "UPDATE seckill_refund SET status = 'FAILED', attempts = attempts + 1,"
                        + " last_error = ?, lease_owner = NULL, lease_until = NULL"
                        + " WHERE id = ? AND lease_owner = ?",
                truncate(reason), task.refundId(), worker);
        if (moved != 1) {
            throw new IllegalStateException("refund " + task.refundId() + " lease was lost");
        }
    }

    @Override
    public Optional<SeckillRefundTask> find(long refundId) {
        List<SeckillRefundTask> rows = jdbc.query(
                "SELECT rf.id, rf.order_id, r.reservation_id, r.allocation_id, r.sku_id,"
                        + " r.quantity, rf.amount_cents, rf.refund_ref, rf.status, rf.attempts,"
                        + " rf.next_run_at"
                        + " FROM seckill_refund rf"
                        + " JOIN seckill_reservation r ON r.order_id = rf.order_id"
                        + " WHERE rf.id = ?",
                (rs, rowNum) -> new SeckillRefundTask(rs.getLong("id"),
                        rs.getLong("order_id"), rs.getString("reservation_id"),
                        rs.getLong("allocation_id"), rs.getLong("sku_id"),
                        rs.getLong("quantity"), rs.getLong("amount_cents"),
                        rs.getString("refund_ref"), rs.getString("status"),
                        rs.getInt("attempts"), rs.getTimestamp("next_run_at").toInstant()),
                refundId);
        return rows.stream().findFirst();
    }

    private RefundRow lock(long refundId) {
        List<RefundRow> rows = jdbc.query(
                "SELECT rf.order_id, rf.amount_cents, rf.status, rf.lease_owner,"
                        + " r.allocation_id, r.sku_id, r.quantity"
                        + " FROM seckill_refund rf"
                        + " JOIN seckill_reservation r ON r.order_id = rf.order_id"
                        + " WHERE rf.id = ? FOR UPDATE",
                (rs, rowNum) -> new RefundRow(rs.getLong("order_id"),
                        rs.getLong("amount_cents"), rs.getString("status"),
                        rs.getString("lease_owner"), rs.getLong("allocation_id"),
                        rs.getLong("sku_id"), rs.getLong("quantity")),
                refundId);
        return rows.stream().findFirst()
                .orElseThrow(() -> new IllegalArgumentException("no refund " + refundId));
    }

    private static String truncate(String reason) {
        if (reason == null) {
            return null;
        }
        return reason.length() <= 512 ? reason : reason.substring(0, 512);
    }

    private record RefundRow(long orderId, long amountCents, String status, String leaseOwner,
            long allocationId, long skuId, long quantity) {
    }
}
