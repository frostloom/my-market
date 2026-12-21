package com.frostloom.market.edge.messaging;

import java.util.List;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/** MySQL-backed shared realtime event log so any Edge replica can relay pushes. */
final class JdbcMessagingRealtimeEventStore implements MessagingRealtimeEventStore {

    private final JdbcTemplate jdbc;

    JdbcMessagingRealtimeEventStore(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public void append(String originId, String subjectId, String payloadJson, long createdAtMillis) {
        jdbc.update(
                "INSERT INTO messaging_realtime_event (origin_id, subject_id, payload_json, created_at_ms)"
                        + " VALUES (?, ?, ?, ?)",
                originId, subjectId, payloadJson, createdAtMillis);
    }

    @Override
    public List<StoredEvent> after(long id, int limit) {
        return jdbc.query(
                "SELECT id, origin_id, subject_id, payload_json FROM messaging_realtime_event"
                        + " WHERE id > ? ORDER BY id LIMIT ?",
                (rs, rowNum) -> new StoredEvent(
                        rs.getLong("id"), rs.getString("origin_id"),
                        rs.getString("subject_id"), rs.getString("payload_json")),
                id, limit);
    }

    @Override
    public long latestId() {
        Long latest = jdbc.queryForObject(
                "SELECT COALESCE(MAX(id), 0) FROM messaging_realtime_event", Long.class);
        return latest == null ? 0L : latest;
    }

    @Override
    public void deleteOlderThan(long cutoffMillis) {
        jdbc.update("DELETE FROM messaging_realtime_event WHERE created_at_ms < ?", cutoffMillis);
    }
}
