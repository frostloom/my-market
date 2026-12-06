package com.frostloom.market.trade.checkout;

import com.frostloom.market.trade.messaging.outbox.OutboxPublisher;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * Writes checkout events into the durable outbox.
 *
 * <p>The event id is derived from the type and the aggregate reference, not
 * generated: a retried command reproduces it, the unique key refuses the second
 * row, and the relay still delivers the intent exactly once.
 *
 * <p>This is a plain insert on purpose. The caller enqueues inside its own
 * transaction, so the event and the state it describes commit together; a
 * store that opened its own transaction would let the event outlive a rolled
 * back checkout.
 */
public final class JdbcOutboxPort implements OutboxPort, AutoCloseable {

    private final JdbcTemplate jdbc;

    public JdbcOutboxPort(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcOutboxPort(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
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
    public void enqueue(String eventType, long aggregateId, String aggregateRef) {
        String eventId = OutboxPublisher.eventId(eventType, aggregateRef);
        String payload = "{\"ref\":\"" + aggregateRef + "\"}";
        try {
            jdbc.update("INSERT INTO outbox_event (event_id, event_type, aggregate_id, payload,"
                            + " status, attempts) VALUES (?, ?, ?, ?, 'PENDING', 0)",
                    eventId, eventType, aggregateId, payload);
        } catch (DuplicateKeyException sameLogicalEvent) {
            // The stable id means the intent is already recorded; the row that
            // exists is the one the relay will deliver.
        }
    }

    /** This aggregate's events of one type; a test's own id keeps it isolated. */
    public int countByAggregate(long aggregateId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM outbox_event WHERE aggregate_id = ?", Integer.class,
                aggregateId);
        return count == null ? 0 : count;
    }
}
