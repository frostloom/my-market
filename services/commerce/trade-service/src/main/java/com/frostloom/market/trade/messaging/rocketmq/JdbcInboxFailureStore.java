package com.frostloom.market.trade.messaging.rocketmq;

import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * The durable poison log, in Trade's own database.
 *
 * <p>It is a separate table from the inbox deduplicator on purpose. An inbox row
 * means "this message was applied"; a failure row means "this message was
 * rejected". Mixing them would let a poison record make a later valid message
 * look already-applied.
 *
 * <p>A redelivery of a message already recorded is a no-op: the record is keyed
 * on the broker's message id, and re-recording the same rejection would only
 * churn the table.
 */
public final class JdbcInboxFailureStore implements InboxFailureStore {

    private final JdbcTemplate jdbc;

    public JdbcInboxFailureStore(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public void record(String topic, String messageId, String eventId, String payloadSha,
            int payloadLen, String reason) {
        try {
            jdbc.update("INSERT INTO inbox_failure"
                            + " (topic, message_id, event_id, payload_sha, payload_len, reason)"
                            + " VALUES (?, ?, ?, ?, ?, ?)",
                    topic, messageId, eventId, payloadSha, payloadLen, truncate(reason));
        } catch (DuplicateKeyException alreadyRecorded) {
            // The same rejection, again. Nothing to add.
        }
    }

    /** The reason column is bounded; a decoder error can be arbitrarily long. */
    private static String truncate(String reason) {
        if (reason == null) {
            return "";
        }
        return reason.length() <= 512 ? reason : reason.substring(0, 512);
    }
}
