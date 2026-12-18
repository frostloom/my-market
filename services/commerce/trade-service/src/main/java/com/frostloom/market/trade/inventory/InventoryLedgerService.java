package com.frostloom.market.trade.inventory;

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
 * The authoritative inventory ledger.
 *
 * <p>Every movement is a single conditional {@code UPDATE}. The condition
 * carries the rule — the source bucket has enough — so the database decides
 * under its own row lock. A read-then-write in Java would let two threads read
 * the same count and both pass a check that only one of them should; the
 * concurrency test exercises exactly that race.
 *
 * <p>The ledger's {@code CHECK} constraints are a second line of defence: the
 * buckets must sum to the traceable total and none may go negative. The
 * conditional update means the application never relies on them to refuse
 * business operations — it refuses first, with a typed exception — but a bug
 * that skipped the condition still cannot commit an inconsistent row.
 *
 * <p>Reservations are idempotent on {@code (owner_type, owner_id, idem_key)}.
 * A retried request returns the original reservation instead of taking a second
 * unit; the unique index makes that true even under concurrent retries, where
 * the loser of the insert race reads back the winner's row.
 */
public final class InventoryLedgerService implements AutoCloseable, ShopStockWriter {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;

    public InventoryLedgerService(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public InventoryLedgerService(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
        PlatformTransactionManager manager = new DataSourceTransactionManager(dataSource);
        this.transaction = new TransactionTemplate(manager);
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    /**
     * Adds stock and raises the traceable total by the same amount.
     *
     * <p>Both columns move in one statement, so conservation holds even if two
     * stock-ins race: the row is locked for the duration of the update.
     */
    public void stockIn(long skuId, long quantity, String reason, String idemKey) {
        requirePositive(quantity, "stockIn quantity");
        requireKey(idemKey);
        transaction.executeWithoutResult(status -> {
            // The movement row is the idempotency anchor. Inserting it first
            // means a retry loses at the unique key before it touches the
            // ledger, and a concurrent retry's ledger update rolls back with
            // the insert.
            try {
                jdbc.update("INSERT INTO inventory_movement"
                                + " (movement_kind, idem_key, sku_id, quantity)"
                                + " VALUES ('STOCK_IN', ?, ?, ?)",
                        idemKey, skuId, quantity);
            } catch (DuplicateKeyException replay) {
                // The same receipt was already applied; a retry is a no-op.
                status.setRollbackOnly();
                return;
            }
            jdbc.update("INSERT INTO inventory_ledger (sku_id, ordinary_available, traceable_total)"
                            + " VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE"
                            + " ordinary_available = ordinary_available + VALUES(ordinary_available),"
                            + " traceable_total = traceable_total + VALUES(traceable_total)",
                    skuId, quantity, quantity);
        });
    }

    /**
     * Holds stock for an owner, or returns the reservation a retry already made.
     *
     * <p>The conditional update is the concurrency control: {@code WHERE
     * ordinary_available >= ?} makes the database refuse the eleventh buyer
     * rather than let two threads both see ten available. When it matches no
     * row, there was not enough stock, and the caller gets a typed refusal.
     */
    public long reserve(long skuId, long quantity, OwnerType ownerType, long ownerId, String idemKey) {
        requirePositive(quantity, "reserve quantity");
        Optional<Long> existing = findReservation(ownerType, ownerId, idemKey);
        if (existing.isPresent()) {
            return existing.get();
        }
        return transaction.execute(status -> {
            int moved = jdbc.update(
                    "UPDATE inventory_ledger SET ordinary_available = ordinary_available - ?,"
                            + " order_reserved = order_reserved + ?"
                            + " WHERE sku_id = ? AND ordinary_available >= ?",
                    quantity, quantity, skuId, quantity);
            if (moved == 0) {
                throw new InsufficientStockException("sku " + skuId + " cannot reserve " + quantity);
            }
            try {
                jdbc.update("INSERT INTO inventory_reservation"
                                + " (sku_id, quantity, owner_type, owner_id, idem_key, status)"
                                + " VALUES (?, ?, ?, ?, ?, 'HELD')",
                        skuId, quantity, ownerType.name(), ownerId, idemKey);
            } catch (DuplicateKeyException concurrentRetry) {
                // Another thread inserted the same idempotency key between our
                // lookup and this insert. Its reservation is the one that holds
                // the stock, so roll back our own movement and return its id.
                status.setRollbackOnly();
                return findReservation(ownerType, ownerId, idemKey)
                        .orElseThrow(() -> new IllegalStateException(
                                "duplicate idempotency key with no visible reservation", concurrentRetry));
            }
            return jdbc.queryForObject("SELECT LAST_INSERT_ID()", Long.class);
        });
    }

    /**
     * Turns a held reservation into a sale.
     *
     * <p>The status-and-version condition on the reservation update is what
     * decides a commit-versus-release race: whichever transitions first wins,
     * and the loser matches no row and is refused rather than moving stock it
     * no longer owns.
     */
    public void commit(long reservationId, long expectedVersion) {
        transaction.executeWithoutResult(status -> {
            Reservation reservation = requireReservation(reservationId);
            int transitioned = jdbc.update(
                    "UPDATE inventory_reservation SET status = 'COMMITTED', version = version + 1"
                            + " WHERE id = ? AND status = 'HELD' AND version = ?",
                    reservationId, expectedVersion);
            if (transitioned == 0) {
                throw new OptimisticLockException(
                        "reservation " + reservationId + " is not HELD at version " + expectedVersion);
            }
            jdbc.update("UPDATE inventory_ledger SET order_reserved = order_reserved - ?,"
                            + " sold = sold + ? WHERE sku_id = ?",
                    reservation.quantity(), reservation.quantity(), reservation.skuId());
        });
    }

    /** Returns a held reservation's stock to available. Same race rule as commit. */
    public void release(long reservationId, long expectedVersion, String reason) {
        transaction.executeWithoutResult(status -> {
            Reservation reservation = requireReservation(reservationId);
            int transitioned = jdbc.update(
                    "UPDATE inventory_reservation SET status = 'RELEASED', version = version + 1"
                            + " WHERE id = ? AND status = 'HELD' AND version = ?",
                    reservationId, expectedVersion);
            if (transitioned == 0) {
                throw new OptimisticLockException(
                        "reservation " + reservationId + " is not HELD at version " + expectedVersion);
            }
            jdbc.update("UPDATE inventory_ledger SET order_reserved = order_reserved - ?,"
                            + " ordinary_available = ordinary_available + ?, returned = returned + ?"
                            + " WHERE sku_id = ?",
                    reservation.quantity(), reservation.quantity(), reservation.quantity(), reservation.skuId());
        });
    }

    /**
     * Moves stock from the ordinary bucket into a seckill campaign's allocation.
     *
     * <p>Idempotent on the allocation's idempotency key: a replayed allocation
     * returns the original allocation id instead of reserving a second slice.
     */
    public long allocateToSeckill(long skuId, long quantity, String campaignRef, String idemKey) {
        requirePositive(quantity, "allocation quantity");
        Optional<Long> existing = find("SELECT id FROM inventory_allocation WHERE idem_key = ?", idemKey);
        if (existing.isPresent()) {
            return existing.get();
        }
        return transaction.execute(status -> {
            int moved = jdbc.update(
                    "UPDATE inventory_ledger SET ordinary_available = ordinary_available - ?,"
                            + " seckill_allocated = seckill_allocated + ?"
                            + " WHERE sku_id = ? AND ordinary_available >= ?",
                    quantity, quantity, skuId, quantity);
            if (moved == 0) {
                throw new InsufficientStockException("sku " + skuId + " cannot allocate " + quantity);
            }
            try {
                jdbc.update("INSERT INTO inventory_allocation (sku_id, quantity, campaign_ref, idem_key)"
                        + " VALUES (?, ?, ?, ?)", skuId, quantity, campaignRef, idemKey);
            } catch (DuplicateKeyException concurrentRetry) {
                status.setRollbackOnly();
                return find("SELECT id FROM inventory_allocation WHERE idem_key = ?", idemKey)
                        .orElseThrow(() -> new IllegalStateException(
                                "duplicate allocation key with no visible row", concurrentRetry));
            }
            return jdbc.queryForObject("SELECT LAST_INSERT_ID()", Long.class);
        });
    }

    /**
     * Returns part or all of an allocation to the ordinary bucket.
     *
     * <p>The allocation's own {@code returned <= quantity} constraint bounds the
     * return; the conditional update on the allocation row refuses a return
     * larger than what remains allocated rather than letting the ledger go
     * negative.
     */
    public void returnAllocation(long allocationId, long quantity, String idemKey) {
        requirePositive(quantity, "return quantity");
        requireKey(idemKey);
        transaction.executeWithoutResult(status -> {
            Allocation allocation = requireAllocation(allocationId);
            try {
                jdbc.update("INSERT INTO inventory_movement"
                                + " (movement_kind, idem_key, sku_id, quantity, reference_id)"
                                + " VALUES ('ALLOCATION_RETURN', ?, ?, ?, ?)",
                        idemKey, allocation.skuId(), quantity, allocationId);
            } catch (DuplicateKeyException replay) {
                // The same return was already applied; a retry is a no-op.
                status.setRollbackOnly();
                return;
            }
            int returned = jdbc.update(
                    "UPDATE inventory_allocation SET returned = returned + ?"
                            + " WHERE id = ? AND returned + ? <= quantity",
                    quantity, allocationId, quantity);
            if (returned == 0) {
                throw new InsufficientStockException(
                        "allocation " + allocationId + " cannot return " + quantity);
            }
            jdbc.update("UPDATE inventory_ledger SET ordinary_available = ordinary_available + ?,"
                            + " seckill_allocated = seckill_allocated - ?, returned = returned + ?"
                            + " WHERE sku_id = ?",
                    quantity, quantity, quantity, allocation.skuId());
        });
    }

    public long available(long skuId) {
        return bucket(skuId, "ordinary_available");
    }

    public long reserved(long skuId) {
        return bucket(skuId, "order_reserved");
    }

    public long sold(long skuId) {
        return bucket(skuId, "sold");
    }

    public long allocated(long skuId) {
        return bucket(skuId, "seckill_allocated");
    }

    public long traceableTotal(long skuId) {
        return bucket(skuId, "traceable_total");
    }

    public long reservationVersion(long reservationId) {
        return requireReservation(reservationId).version();
    }

    private long bucket(long skuId, String column) {
        Long value = jdbc.queryForObject(
                "SELECT " + column + " FROM inventory_ledger WHERE sku_id = ?", Long.class, skuId);
        return value == null ? 0 : value;
    }

    private Optional<Long> findReservation(OwnerType ownerType, long ownerId, String idemKey) {
        return jdbc.query("SELECT id FROM inventory_reservation"
                                + " WHERE owner_type = ? AND owner_id = ? AND idem_key = ?",
                        (rs, rowNum) -> rs.getLong(1), ownerType.name(), ownerId, idemKey)
                .stream().findFirst();
    }

    private Optional<Long> find(String sql, String idemKey) {
        return jdbc.query(sql, (rs, rowNum) -> rs.getLong(1), idemKey).stream().findFirst();
    }

    private Reservation requireReservation(long reservationId) {
        List<Reservation> rows = jdbc.query(
                "SELECT sku_id, quantity, version FROM inventory_reservation WHERE id = ?",
                (rs, rowNum) -> new Reservation(
                        rs.getLong("sku_id"), rs.getLong("quantity"), rs.getLong("version")),
                reservationId);
        return rows.stream().findFirst()
                .orElseThrow(() -> new IllegalArgumentException("unknown reservation " + reservationId));
    }

    private Allocation requireAllocation(long allocationId) {
        List<Allocation> rows = jdbc.query(
                "SELECT sku_id FROM inventory_allocation WHERE id = ?",
                (rs, rowNum) -> new Allocation(rs.getLong("sku_id")), allocationId);
        return rows.stream().findFirst()
                .orElseThrow(() -> new IllegalArgumentException("unknown allocation " + allocationId));
    }

    private static void requireKey(String idemKey) {
        if (idemKey == null || idemKey.isBlank()) {
            throw new IllegalArgumentException("a ledger movement needs an idempotency key");
        }
    }

    private static void requirePositive(long quantity, String what) {
        if (quantity <= 0) {
            throw new IllegalArgumentException(what + " must be positive, was " + quantity);
        }
    }

    private record Reservation(long skuId, long quantity, long version) {
    }

    private record Allocation(long skuId) {
    }

    @Override
    public void close() {
        // The datasource holds no pool of its own; nothing to release.
    }
}
