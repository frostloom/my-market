package com.frostloom.market.trade.payment;

import com.frostloom.market.trade.inventory.OptimisticLockException;
import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import com.frostloom.market.trade.messaging.outbox.OutboxStore;
import java.sql.PreparedStatement;
import java.sql.Statement;
import java.sql.Timestamp;
import java.time.Instant;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * JDBC persistence for payment, deadlines and the outbox.
 *
 * <p>Every write here is conditional on the state it expects: a callback
 * settles only a row that is not yet terminal, and the deadline acts only on a
 * row whose generation matches the caller's lease. The condition is what makes
 * a concurrent duplicate a no-op rather than a second charge.
 */
public final class JdbcPaymentStore implements PaymentRepository, CheckoutPort, OutboxRepository,
        DeadlineTaskRepository, OutboxStore, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;

    public JdbcPaymentStore(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcPaymentStore(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
        PlatformTransactionManager manager = new DataSourceTransactionManager(dataSource);
        this.transaction = new TransactionTemplate(manager);
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    /** Runs the body in one transaction: settlement and its outbox event commit together. */
    public void inTransaction(Runnable body) {
        transaction.executeWithoutResult(status -> body.run());
    }

    /** The datasource, for the inbox deduplicator this store does not own. */
    public DataSource dataSource() {
        if (!(jdbc.getDataSource() instanceof DataSource source)) {
            throw new IllegalStateException("the store was built without a datasource");
        }
        return source;
    }

    /** Seeds a pending checkout for a buyer; returns its id. */
    public long insertCheckout(String subjectId, long payableCents, long quoteVersion) {
        KeyHolder keys = new GeneratedKeyHolder();
        jdbc.update(connection -> {
            PreparedStatement statement = connection.prepareStatement(
                    "INSERT INTO checkout (subject_id, idem_key, payable_cents, shipping_method,"
                            + " shipping_fee_cents, status, quote_version)"
                            + " VALUES (?, CONCAT('seed-', UUID()), ?, 'flat', 800,"
                            + " 'PENDING_PAYMENT', ?)",
                    Statement.RETURN_GENERATED_KEYS);
            statement.setString(1, subjectId);
            statement.setLong(2, payableCents);
            statement.setLong(3, quoteVersion);
            return statement;
        }, keys);
        return keys.getKey().longValue();
    }

    /** The id of the most recently inserted checkout; used by a seeding test only. */
    public long lastCheckoutId() {
        return jdbc.queryForObject("SELECT MAX(id) FROM checkout", Long.class);
    }

    public String outboxStatus(long aggregateId) {
        return jdbc.queryForObject(
                "SELECT status FROM outbox_event WHERE aggregate_id = ? ORDER BY id LIMIT 1",
                String.class, aggregateId);
    }

    public long attemptVersion(long tradeId) {
        return jdbc.queryForObject(
                "SELECT version FROM payment_attempt WHERE id = ?", Long.class, tradeId);
    }

    public int countAttempts(long checkoutId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM payment_attempt WHERE checkout_id = ?", Integer.class, checkoutId);
        return count == null ? 0 : count;
    }

    /** Test hook: seeds stock through the ledger's own accounting. */
    public void stockIn(long skuId, long quantity) {
        jdbc.update("INSERT INTO inventory_ledger (sku_id, ordinary_available, traceable_total)"
                + " VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE"
                + " ordinary_available = ordinary_available + VALUES(ordinary_available),"
                + " traceable_total = traceable_total + VALUES(traceable_total)",
                skuId, quantity, quantity);
    }

    /** Test hook: takes a hold the way the checkout port does, for this buyer. */
    public long reserveFor(long skuId, long quantity, String idemKey) {
        int moved = jdbc.update("UPDATE inventory_ledger SET ordinary_available = ordinary_available - ?,"
                + " order_reserved = order_reserved + ? WHERE sku_id = ? AND ordinary_available >= ?",
                quantity, quantity, skuId, quantity);
        if (moved == 0) {
            throw new IllegalStateException("sku " + skuId + " cannot reserve " + quantity);
        }
        KeyHolder keys = new GeneratedKeyHolder();
        jdbc.update(connection -> {
            PreparedStatement statement = connection.prepareStatement(
                    "INSERT INTO inventory_reservation (sku_id, quantity, owner_type, owner_id,"
                            + " idem_key, status, version) VALUES (?, ?, 'CUSTOMER', 0, ?, 'HELD', 0)",
                    Statement.RETURN_GENERATED_KEYS);
            statement.setLong(1, skuId);
            statement.setLong(2, quantity);
            statement.setString(3, idemKey);
            return statement;
        }, keys);
        return keys.getKey().longValue();
    }

    /** Test hook: the checkout the hold belongs to. */
    public void linkReservation(long checkoutId, long reservationId) {
        jdbc.update("INSERT INTO checkout_reservation (checkout_id, line_id, reservation_id)"
                + " VALUES (?, ?, ?)", checkoutId, reservationId, reservationId);
    }

    /** Test hook: one reservation's status for this checkout. */
    public String reservationStatus(long checkoutId) {
        return jdbc.queryForObject(
                "SELECT r.status FROM inventory_reservation r"
                        + " JOIN checkout_reservation cr ON cr.reservation_id = r.id"
                        + " WHERE cr.checkout_id = ?", String.class, checkoutId);
    }

    /** Test hook: one inventory bucket. */
    public long ledgerColumn(long skuId, String column) {
        return jdbc.queryForObject(
                "SELECT " + column + " FROM inventory_ledger WHERE sku_id = ?", Long.class, skuId);
    }

    public String firstEventId(long aggregateId) {
        return jdbc.queryForObject(
                "SELECT event_id FROM outbox_event WHERE aggregate_id = ? ORDER BY id LIMIT 1",
                String.class, aggregateId);
    }

    public long deadlineFor(long checkoutId) {
        return jdbc.queryForObject(
                "SELECT id FROM payment_deadline_task WHERE checkout_id = ?", Long.class, checkoutId);
    }

    public void bumpGeneration(long taskId) {
        jdbc.update("UPDATE payment_deadline_task SET generation = generation + 1 WHERE id = ?", taskId);
    }

    public void poison(long taskId) {
        jdbc.update("UPDATE payment_deadline_task SET poisoned = TRUE WHERE id = ?", taskId);
    }

    public String deadlineStatus(long taskId) {
        return jdbc.queryForObject(
                "SELECT status FROM payment_deadline_task WHERE id = ?", String.class, taskId);
    }

    public int deadlineAttempts(long taskId) {
        return jdbc.queryForObject(
                "SELECT attempts FROM payment_deadline_task WHERE id = ?", Integer.class, taskId);
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own; DriverManagerDataSource
        // closes each connection when it is returned.
    }

    // ---- PaymentRepository ----

    @Override
    public Optional<PaymentAttempt> findByIdemKey(String subjectId, String idemKey) {
        return query("SELECT id, checkout_id, subject_id, amount_cents, quote_version, provider, status,"
                        + " version FROM payment_attempt WHERE subject_id = ? AND idem_key = ?",
                subjectId, idemKey);
    }

    @Override
    public Optional<PaymentAttempt> findAttempt(long tradeId) {
        return query("SELECT id, checkout_id, subject_id, amount_cents, quote_version, provider, status,"
                + " version FROM payment_attempt WHERE id = ?", tradeId);
    }

    private Optional<PaymentAttempt> query(String sql, Object... args) {
        List<PaymentAttempt> rows = jdbc.query(sql, (rs, rowNum) -> new PaymentAttempt(
                rs.getLong("id"), rs.getLong("checkout_id"), rs.getString("subject_id"),
                rs.getLong("amount_cents"), rs.getLong("quote_version"), rs.getString("provider"),
                rs.getString("status"), rs.getLong("version")), args);
        return rows.stream().findFirst();
    }

    @Override
    public PaymentAttempt save(PaymentAttempt attempt, String subjectId, String idemKey) {
        if (attempt.tradeId() == 0) {
            KeyHolder keys = new GeneratedKeyHolder();
            try {
                jdbc.update(connection -> {
                    PreparedStatement statement = connection.prepareStatement(
                            "INSERT INTO payment_attempt (checkout_id, subject_id, idem_key, amount_cents,"
                                    + " quote_version, provider, status, version)"
                                    + " VALUES (?, ?, ?, ?, ?, ?, ?, 0)",
                            Statement.RETURN_GENERATED_KEYS);
                    statement.setLong(1, attempt.checkoutId());
                    statement.setString(2, subjectId);
                    statement.setString(3, idemKey);
                    statement.setLong(4, attempt.amountCents());
                    statement.setLong(5, attempt.quoteVersion());
                    statement.setString(6, attempt.provider());
                    statement.setString(7, attempt.status());
                    return statement;
                }, keys);
            } catch (DuplicateKeyException concurrentRetry) {
                // A concurrent replay inserted first; its row is the attempt.
                return findByIdemKey(subjectId, idemKey).orElseThrow(() -> concurrentRetry);
            }
            long id = keys.getKey().longValue();
            return new PaymentAttempt(id, attempt.checkoutId(), attempt.subjectId(),
                    attempt.amountCents(), attempt.quoteVersion(), attempt.provider(),
                    attempt.status(), 0);
        }
        int moved = jdbc.update("UPDATE payment_attempt SET provider = ?, status = ?, version = version + 1"
                        + " WHERE id = ? AND version = ?",
                attempt.provider(), attempt.status(), attempt.tradeId(), attempt.version() - 1);
        if (moved == 0) {
            throw new OptimisticLockException("payment attempt " + attempt.tradeId() + " moved under us");
        }
        return attempt;
    }

    @Override
    public int countSettled(long tradeId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM payment_attempt WHERE id = ? AND status = 'SUCCEEDED'",
                Integer.class, tradeId);
        return count == null ? 0 : count;
    }

    @Override
    public String attemptStatus(long tradeId) {
        return findAttempt(tradeId).map(PaymentAttempt::status).orElse(null);
    }

    // ---- CheckoutPort ----

    @Override
    public String ownerSubjectId(long checkoutId) {
        List<String> rows = jdbc.query("SELECT subject_id FROM checkout WHERE id = ?",
                (rs, rowNum) -> rs.getString("subject_id"), checkoutId);
        return rows.stream().findFirst().orElse(null);
    }

    @Override
    public long quoteVersion(long checkoutId) {
        Long version = jdbc.queryForObject(
                "SELECT quote_version FROM checkout WHERE id = ?", Long.class, checkoutId);
        return version == null ? 0 : version;
    }

    @Override
    public long payableCents(long checkoutId) {
        return jdbc.queryForObject("SELECT payable_cents FROM checkout WHERE id = ?",
                Long.class, checkoutId);
    }

    @Override
    public String checkoutStatus(long checkoutId) {
        List<String> rows = jdbc.query("SELECT status FROM checkout WHERE id = ?",
                (rs, rowNum) -> rs.getString("status"), checkoutId);
        return rows.stream().findFirst().orElse(null);
    }

    @Override
    public String confirmOperation(long checkoutId) {
        List<String> rows = jdbc.query("SELECT idem_key FROM checkout WHERE id = ?",
                (rs, rowNum) -> rs.getString("idem_key"), checkoutId);
        return rows.stream().findFirst()
                .orElseThrow(() -> new NoSuchElementException("no checkout " + checkoutId));
    }

    /**
     * Marks a checkout paid, but only from a state that may still be paid.
     *
     * <p>A closed checkout must not be resurrected by a late success; the
     * conditional update is what refuses it even when the caller's earlier
     * status read is stale.
     */
    @Override
    public void markPaid(long checkoutId) {
        int moved = jdbc.update("UPDATE checkout SET status = 'PAID'"
                + " WHERE id = ? AND status IN ('PENDING_PAYMENT', 'PAYMENT_CHECKING')", checkoutId);
        if (moved == 0) {
            throw new IllegalStateException("checkout " + checkoutId + " is no longer payable");
        }
    }

    /** The fulfilment scheduler is wired in by the context; the store has no opinion of its own. */
    private java.util.function.LongConsumer fulfillmentScheduler = checkoutId -> { };

    public void setFulfillmentScheduler(java.util.function.LongConsumer scheduler) {
        this.fulfillmentScheduler = scheduler;
    }

    @Override
    public void scheduleFulfillment(long checkoutId) {
        fulfillmentScheduler.accept(checkoutId);
    }

    @Override
    public void markClosed(long checkoutId) {
        jdbc.update("UPDATE checkout SET status = 'CLOSED'"
                + " WHERE id = ? AND status IN ('PENDING_PAYMENT', 'PAYMENT_CHECKING')", checkoutId);
    }

    @Override
    public void commitStock(long checkoutId) {
        moveStock(checkoutId, "COMMITTED", "order_reserved = order_reserved - ?,"
                + " sold = sold + ?");
    }

    @Override
    public void releaseStock(long checkoutId) {
        moveStock(checkoutId, "RELEASED", "order_reserved = order_reserved - ?,"
                + " ordinary_available = ordinary_available + ?,"
                + " returned = returned + ?");
    }

    /**
     * Moves every hold the checkout took, once.
     *
     * <p>The status transition is the guard: a second settlement or a close
     * after a payment finds the holds no longer HELD, moves nothing, and does
     * not touch the ledger a second time. The ledger update is per reservation
     * so the amount moved is the amount that reservation holds, not a total
     * re-derived from the order.
     */
    private void moveStock(long checkoutId, String newStatus, String ledgerUpdate) {
        List<long[]> holds = jdbc.query(
                "SELECT r.id, r.sku_id, r.quantity, r.version FROM inventory_reservation r"
                        + " JOIN checkout_reservation cr ON cr.reservation_id = r.id"
                        + " WHERE cr.checkout_id = ? AND r.status = 'HELD'",
                (rs, rowNum) -> new long[] {rs.getLong("id"), rs.getLong("sku_id"),
                        rs.getLong("quantity"), rs.getLong("version")},
                checkoutId);
        for (long[] hold : holds) {
            int moved = jdbc.update("UPDATE inventory_reservation SET status = ?,"
                            + " version = version + 1 WHERE id = ? AND status = 'HELD'"
                            + " AND version = ?",
                    newStatus, hold[0], hold[3]);
            if (moved == 0) {
                continue;
            }
            // One bound quantity per `?` in the caller's SET clause, then the
            // SKU. The quantities are the hold's own, never re-derived.
            int placeholders = (int) ledgerUpdate.chars().filter(c -> c == '?').count();
            Object[] args = new Object[placeholders + 1];
            for (int i = 0; i < placeholders; i++) {
                args[i] = hold[2];
            }
            args[placeholders] = hold[1];
            jdbc.update("UPDATE inventory_ledger SET " + ledgerUpdate + " WHERE sku_id = ?", args);
        }
    }

    // ---- DeadlineTaskRepository ----

    @Override
    public long create(long checkoutId, Instant dueAt) {
        try {
            jdbc.update("INSERT INTO payment_deadline_task (checkout_id, due_at, status, generation,"
                            + " attempts, poisoned) VALUES (?, ?, 'PENDING', 1, 0, FALSE)",
                    checkoutId, Timestamp.from(dueAt));
        } catch (DuplicateKeyException alreadyScheduled) {
            // A replay of begin-payment: the original deadline stands.
        }
        return jdbc.queryForObject(
                "SELECT id FROM payment_deadline_task WHERE checkout_id = ?", Long.class, checkoutId);
    }

    @Override
    public Optional<Task> findTask(long taskId) {
        List<Task> rows = jdbc.query(
                "SELECT id, checkout_id, due_at, status, generation, attempts, poisoned"
                        + " FROM payment_deadline_task WHERE id = ?",
                (rs, rowNum) -> new Task(rs.getLong("id"), rs.getLong("checkout_id"),
                        rs.getTimestamp("due_at").toInstant(), rs.getString("status"),
                        rs.getLong("generation"), rs.getInt("attempts"), rs.getBoolean("poisoned")),
                taskId);
        return rows.stream().findFirst();
    }

    /**
     * Writes the task only while the caller still holds its lease.
     *
     * <p>A zero-row update is not "nothing to do": it means another worker's
     * generation has superseded this one, and the caller must not believe it
     * acted.
     */
    @Override
    public List<Task> dueBefore(Instant now) {
        return jdbc.query(
                "SELECT id, checkout_id, due_at, status, generation, attempts, poisoned"
                        + " FROM payment_deadline_task WHERE status = 'PENDING' AND due_at <= ?"
                        + " ORDER BY due_at, id",
                (rs, rowNum) -> new Task(rs.getLong("id"), rs.getLong("checkout_id"),
                        rs.getTimestamp("due_at").toInstant(), rs.getString("status"),
                        rs.getLong("generation"), rs.getInt("attempts"), rs.getBoolean("poisoned")),
                Timestamp.from(now));
    }

    @Override
    public void save(Task task) {
        int moved = jdbc.update(
                "UPDATE payment_deadline_task SET status = ?, attempts = ? WHERE id = ? AND generation = ?",
                task.status(), task.attempts(), task.taskId(), task.generation());
        if (moved == 0) {
            throw new StaleLeaseException("deadline task " + task.taskId() + " generation "
                    + task.generation() + " was superseded");
        }
    }

    // ---- OutboxRepository ----

    @Override
    public void enqueue(OutboxEvent event) {
        try {
            jdbc.update("INSERT INTO outbox_event (event_id, event_type, aggregate_id, payload, status,"
                            + " attempts) VALUES (?, ?, ?, ?, 'PENDING', 0)",
                    event.eventId(), event.eventType(), event.aggregateId(), event.payload());
        } catch (DuplicateKeyException sameLogicalEvent) {
            // The stable event id means a re-enqueue is the same intent; the
            // row that exists is the one that will be delivered.
        }
    }

    // ---- OutboxStore: what the relay sweeps ----

    @Override
    public List<OutboxEvent> pending(int limit) {
        return jdbc.query(
                "SELECT event_id, event_type, aggregate_id, payload, status FROM outbox_event"
                        + " WHERE status = 'PENDING' ORDER BY id LIMIT ?",
                (rs, rowNum) -> new OutboxEvent(rs.getString("event_id"), rs.getString("event_type"),
                        rs.getLong("aggregate_id"), rs.getString("payload"), rs.getString("status")),
                limit);
    }

    @Override
    public void markSent(String eventId) {
        jdbc.update("UPDATE outbox_event SET status = 'SENT', sent_at = CURRENT_TIMESTAMP"
                + " WHERE event_id = ? AND status = 'PENDING'", eventId);
    }

    @Override
    public void recordAttempt(String eventId) {
        jdbc.update("UPDATE outbox_event SET attempts = attempts + 1 WHERE event_id = ?", eventId);
    }

    @Override
    public int countByAggregate(long aggregateId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM outbox_event WHERE aggregate_id = ?", Integer.class, aggregateId);
        return count == null ? 0 : count;
    }

    /** This aggregate's events of one type; a test's own id keeps it isolated. */
    public int countByTypeFor(long aggregateId, String eventType) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM outbox_event WHERE aggregate_id = ? AND event_type = ?",
                Integer.class, aggregateId, eventType);
        return count == null ? 0 : count;
    }

    @Override
    public int countByType(String eventType) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM outbox_event WHERE event_type = ?", Integer.class, eventType);
        return count == null ? 0 : count;
    }
}
