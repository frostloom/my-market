package com.frostloom.market.trade.analytics;

import java.util.List;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Reads and retires analytics outbox rows.
 *
 * <p>The row is the authority: SENT is written only after the broker
 * acknowledged, and a failed attempt increments attempts without retiring the
 * row.
 */
public final class JdbcAnalyticsRelayStore {

    private final JdbcTemplate jdbc;

    public JdbcAnalyticsRelayStore(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    public List<AnalyticsOutboxRow> pending(int limit) {
        return jdbc.query(
                "SELECT event_id, topic, partition_key, envelope_json"
                        + " FROM analytics_outbox WHERE status = 'PENDING'"
                        + " ORDER BY created_at, event_id LIMIT ?",
                (rs, rowNum) -> new AnalyticsOutboxRow(rs.getString("event_id"),
                        rs.getString("topic"), rs.getString("partition_key"),
                        rs.getString("envelope_json")),
                limit);
    }

    public void markSent(String eventId) {
        jdbc.update("UPDATE analytics_outbox SET status = 'SENT',"
                + " sent_at = CURRENT_TIMESTAMP(3) WHERE event_id = ?", eventId);
    }

    public void recordAttempt(String eventId) {
        jdbc.update("UPDATE analytics_outbox SET attempts = attempts + 1 WHERE event_id = ?",
                eventId);
    }
}
