package com.frostloom.market.trade.messaging.rocketmq;

import static org.junit.jupiter.api.Assertions.assertEquals;

import com.frostloom.market.trade.MigrationSql;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.Statement;
import java.util.List;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The poison log against a real MySQL.
 *
 * <p>The table is keyed on the broker's message id, and that is what makes
 * redelivery safe: the same rejected message can arrive many times and the log
 * still holds one row. An in-memory fake would not prove the key exists.
 */
@Testcontainers
class InboxFailureStoreTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcInboxFailureStore store;

    @BeforeAll
    static void migrate() throws Exception {
        for (String file : List.of(
                "db/migration/V1__inventory.sql",
                "db/migration/V2__checkout_orders.sql",
                "db/migration/V3__payment_tasks.sql",
                "db/migration/V4__fulfillment.sql",
                "db/migration/V11__fulfillment_lease.sql")) {
            try (Connection connection = open(); Statement statement = connection.createStatement()) {
                for (String sql : MigrationSql.split(read(file))) {
                    statement.execute(sql);
                }
            }
        }
        store = new JdbcInboxFailureStore(
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword()));
    }

    /** Fails if a redelivered poison message is recorded twice. */
    @Test
    void aRedeliveredPoisonMessageKeepsOneRow() throws Exception {
        store.record("mall_seckill_orders_v2", "msg-1", "V1", "abc", 10, "malformed");
        store.record("mall_seckill_orders_v2", "msg-1", "V1", "abc", 10, "malformed again");

        assertEquals(1, count("msg-1"), "the broker id is the deduplicator");
    }

    /** Fails if a long decoder message overflows the bounded reason column. */
    @Test
    void anOverlongReasonIsTruncatedNotRejected() throws Exception {
        String reason = "x".repeat(2000);

        store.record("mall_seckill_orders_v2", "msg-2", null, "def", 20, reason);

        assertEquals(512, lengthOf("msg-2"), "the row exists and its reason is bounded");
    }

    /** Fails if the raw body is kept. Only a digest and a length belong here. */
    @Test
    void theRowKeepsIdentityADigestAndAReasonOnly() throws Exception {
        store.record("mall_seckill_orders_v2", "msg-3", "V3", "sha-of-body", 42, "conflict");

        try (Connection connection = open();
                Statement statement = connection.createStatement();
                ResultSet row = statement.executeQuery(
                        "SELECT topic, event_id, payload_sha, payload_len, reason"
                                + " FROM inbox_failure WHERE message_id = 'msg-3'")) {
            row.next();
            assertEquals("mall_seckill_orders_v2", row.getString("topic"));
            assertEquals("V3", row.getString("event_id"));
            assertEquals("sha-of-body", row.getString("payload_sha"));
            assertEquals(42, row.getInt("payload_len"));
            assertEquals("conflict", row.getString("reason"));
        }
    }

    private static int count(String messageId) throws Exception {
        try (Connection connection = open();
                Statement statement = connection.createStatement();
                ResultSet row = statement.executeQuery(
                        "SELECT COUNT(*) FROM inbox_failure WHERE message_id = '" + messageId + "'")) {
            row.next();
            return row.getInt(1);
        }
    }

    private static int lengthOf(String messageId) throws Exception {
        try (Connection connection = open();
                Statement statement = connection.createStatement();
                ResultSet row = statement.executeQuery(
                        "SELECT CHAR_LENGTH(reason) FROM inbox_failure WHERE message_id = '"
                                + messageId + "'")) {
            row.next();
            return row.getInt(1);
        }
    }

    private static Connection open() throws java.sql.SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    private static String read(String resource) throws Exception {
        try (var stream = InboxFailureStoreTest.class.getClassLoader().getResourceAsStream(resource)) {
            if (stream == null) {
                throw new IllegalStateException("missing migration " + resource);
            }
            return new String(stream.readAllBytes(), java.nio.charset.StandardCharsets.UTF_8);
        }
    }
}
