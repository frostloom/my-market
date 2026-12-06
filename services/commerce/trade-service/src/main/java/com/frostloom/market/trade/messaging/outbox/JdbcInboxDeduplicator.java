package com.frostloom.market.trade.messaging.outbox;

import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Inbox deduplication in MySQL.
 *
 * <p>The claim is an insert: the primary key is {@code (event_id, consumer)}, so
 * the database itself decides which of two concurrent deliveries wins. The
 * loser gets a duplicate-key error and reports "already applied" rather than
 * granting or shipping a second time.
 */
public final class JdbcInboxDeduplicator implements InboxDeduplicator {

    private final JdbcTemplate jdbc;

    public JdbcInboxDeduplicator(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public boolean claim(String consumer, String eventId) {
        try {
            jdbc.update("INSERT INTO inbox_event (event_id, consumer) VALUES (?, ?)", eventId, consumer);
            return true;
        } catch (DuplicateKeyException alreadyApplied) {
            return false;
        }
    }
}
