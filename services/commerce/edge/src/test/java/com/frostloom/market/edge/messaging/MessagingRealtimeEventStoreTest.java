package com.frostloom.market.edge.messaging;

import static org.junit.jupiter.api.Assertions.assertEquals;

import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.Statement;
import java.util.List;
import javax.sql.DataSource;
import org.junit.jupiter.api.Test;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Realtime relay events live in shared MySQL storage so a replica can push an
 * event appended by another replica without a process-local socket registry.
 */
@Testcontainers
class MessagingRealtimeEventStoreTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    @Test
    void sharedEventsAreReadInOrderAndExpiredRowsAreDeleted() throws Exception {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            String sql;
            try (InputStream stream = MessagingRealtimeEventStoreTest.class
                    .getClassLoader().getResourceAsStream("db/migration/V14__messaging_realtime_events.sql")) {
                if (stream == null) {
                    throw new IllegalStateException("V14 migration is missing from the test classpath");
                }
                sql = new String(stream.readAllBytes(), StandardCharsets.UTF_8);
            }
            for (String part : sql.replaceAll("(?m)^--.*$", "").split(";")) {
                String trimmed = part.trim();
                if (!trimmed.isEmpty()) {
                    statement.execute(trimmed);
                }
            }
        }
        DataSource dataSource = new DriverManagerDataSource(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        JdbcMessagingRealtimeEventStore store = new JdbcMessagingRealtimeEventStore(dataSource);

        assertEquals(0L, store.latestId());
        store.append("origin-a", "buyer-1", "{\"conversationId\":42}", 1000L);
        store.append("origin-a", "merchant-9", "{\"conversationId\":42}", 2000L);

        List<MessagingRealtimeEventStore.StoredEvent> events = store.after(0L, 10);
        assertEquals(2, events.size());
        assertEquals("buyer-1", events.get(0).subjectId());
        assertEquals("origin-a", events.get(0).originId());
        assertEquals(2L, store.latestId());
        assertEquals(1, store.after(events.get(0).id(), 10).size());

        store.deleteOlderThan(1500L);
        assertEquals(1, store.after(0L, 10).size());
        assertEquals("merchant-9", store.after(0L, 10).get(0).subjectId());
    }
}
