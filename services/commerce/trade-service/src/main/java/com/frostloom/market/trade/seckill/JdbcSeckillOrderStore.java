package com.frostloom.market.trade.seckill;

import java.sql.PreparedStatement;
import java.sql.Statement;
import java.time.Duration;
import java.util.List;
import java.util.Optional;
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
public final class JdbcSeckillOrderStore implements SeckillOrderRepository, AutoCloseable {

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
        return transaction.execute(status -> {
            int taken = jdbc.update(
                    "UPDATE inventory_allocation SET held = held + ?"
                            + " WHERE id = ? AND quantity - returned - held >= ?",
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
                                    + " activity_id, sku_id, quantity, seckill_price_cent,"
                                    + " ordinary_price_cent, face_value_cent, bonus_cent,"
                                    + " item_type, promotion_version, accepted_at_ms)"
                                    + " SELECT ?, a.id, a.activity_id, a.sku_id, ?, ?, ?, ?, ?"
                                    + ", ?, ?, ? FROM inventory_allocation a WHERE a.id = ?",
                            Statement.RETURN_GENERATED_KEYS);
                    statement.setString(1, reservationId);
                    statement.setLong(2, snapshot.quantity());
                    statement.setLong(3, snapshot.seckillPriceCents());
                    statement.setLong(4, snapshot.ordinaryPriceCents());
                    statement.setLong(5, snapshot.faceValueCents());
                    statement.setLong(6, snapshot.bonusCents());
                    statement.setInt(7, snapshot.itemType());
                    statement.setLong(8, snapshot.promotionVersion());
                    statement.setLong(9, snapshot.acceptedAtMillis());
                    statement.setLong(10, allocationId);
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
                    "UPDATE seckill_reservation SET released = 1, released_at = CURRENT_TIMESTAMP"
                            + " WHERE reservation_id = ? AND released = 0",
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
                "SELECT reservation_id, released, created_at FROM seckill_reservation"
                        + " WHERE reservation_id = ?",
                (rs, rowNum) -> new SeckillOrderState(
                        rs.getString("reservation_id"),
                        rs.getBoolean("released") ? "closed" : "created",
                        rs.getBoolean("released") ? "timeout" : "",
                        rs.getTimestamp("created_at").toInstant(), 3),
                reservationId);
        return rows.stream().findFirst();
    }

    @Override
    public boolean expireIfDue(String reservationId, Duration timeout) {
        return Boolean.TRUE.equals(transaction.execute(status -> {
            List<ExpiryRow> rows = jdbc.query(
                    "SELECT allocation_id, quantity, released"
                            + " FROM seckill_reservation WHERE reservation_id = ? FOR UPDATE",
                    (rs, rowNum) -> new ExpiryRow(rs.getLong("allocation_id"),
                            rs.getLong("quantity"), rs.getBoolean("released")),
                    reservationId);
            if (rows.isEmpty()) {
                return false;
            }
            ExpiryRow row = rows.get(0);
            if (row.released()) {
                return true;
            }
            int flipped = jdbc.update(
                    "UPDATE seckill_reservation SET released = 1,"
                            + " released_at = CURRENT_TIMESTAMP"
                            + " WHERE reservation_id = ? AND released = 0"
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
                    "SELECT quantity - returned - held AS remaining, sku_id"
                            + " FROM inventory_allocation WHERE id = ? FOR UPDATE",
                    (rs, rowNum) -> new long[] {rs.getLong("remaining"), rs.getLong("sku_id")},
                    allocationId);
            if (rows.isEmpty()) {
                throw new IllegalStateException("no allocation " + allocationId);
            }
            long remaining = rows.get(0)[0];
            long skuId = rows.get(0)[1];
            if (remaining <= 0) {
                return 0L;
            }
            jdbc.update("UPDATE inventory_allocation SET returned = returned + ? WHERE id = ?",
                    remaining, allocationId);
            jdbc.update("UPDATE inventory_ledger SET ordinary_available = ordinary_available + ?,"
                            + " seckill_allocated = seckill_allocated - ?, returned = returned + ?"
                            + " WHERE sku_id = ?",
                    remaining, remaining, remaining, skuId);
            return remaining;
        });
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

    private record ExpiryRow(long allocationId, long quantity, boolean released) {
    }
}
