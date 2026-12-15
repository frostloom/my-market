package com.frostloom.market.analytics;

import java.sql.Timestamp;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * JDBC writer for {@code analytics_outbox}.
 *
 * <p>A duplicate {@code event_id} is the same logical fact being recorded
 * again (a retried command or a recovered transaction); the existing row is
 * the authority and this insert is ignored. The insert intentionally uses the
 * caller's transaction so the fact cannot outlive a rolled-back business write.
 */
public final class JdbcAnalyticsFactOutbox implements AnalyticsFactOutbox {

    private final JdbcTemplate jdbc;

    public JdbcAnalyticsFactOutbox(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcAnalyticsFactOutbox(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    @Override
    public void record(AnalyticsFact fact) {
        String envelope = AnalyticsEnvelopeCodec.encode(fact);
        try {
            jdbc.update("INSERT INTO analytics_outbox"
                            + " (event_id, topic, partition_key, event_type, domain_owner,"
                            + " occurred_at, envelope_json, status, attempts)"
                            + " VALUES (?, ?, ?, ?, ?, ?, ?, 'PENDING', 0)",
                    fact.eventId(), fact.topic(), fact.partitionKey(), fact.type(),
                    fact.domainOwner(), Timestamp.from(fact.occurredAt()), envelope);
        } catch (DuplicateKeyException sameLogicalFact) {
            // Stable event_id: the fact is already recorded by an earlier attempt.
        }
    }
}
