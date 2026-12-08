package com.frostloom.market.trade;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Duration;
import java.util.List;
import javax.sql.DataSource;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;

/**
 * The datasource must be a pool, and it must start without a database.
 *
 * <p>Found by adding 200 ms of network delay to the running trade service: one
 * {@code GET /api/cart} opened five MySQL connections, and one readiness probe
 * opened two. Every JDBC operation was paying a TCP connect, a handshake and an
 * auth round trip, so a 200 ms link turned a 15 ms cart read into 6 s and a
 * checkout into 33 s. Under a real network that is the difference between a
 * page and a timeout.
 *
 * <p>The second half is the constraint the readiness work depends on: the pool
 * must not fail at construction when MySQL is down, or the process crash-loops
 * instead of reporting itself not-ready.
 */
class TradeDataSourceTest {

    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    static {
        MYSQL.start();
    }

    /** Fails if every checkout, cart read and sweep dials the database again. */
    @Test
    void oneConnectionServesManyRequests() throws Exception {
        DataSource source = new TradeConfiguration()
                .dataSource(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        try {
            // Warm the pool: the first call is the one that may open a socket.
            try (Connection warmUp = source.getConnection()) {
                assertTrue(warmUp.isValid(1), "the warm-up connection is not usable");
            }
            long before = serverConnections();
            for (int i = 0; i < 5; i++) {
                try (Connection connection = source.getConnection();
                        Statement statement = connection.createStatement();
                        ResultSet rows = statement.executeQuery("SELECT 1")) {
                    assertTrue(rows.next());
                }
            }
            long opened = serverConnections() - before;

            assertTrue(opened <= 1,
                    "five sequential uses opened " + opened + " new MySQL connections: the datasource is not pooled");
        } finally {
            close(source);
        }
    }

    /**
     * Fails if the pool dials at construction. Trade must boot with MySQL down
     * so readiness can answer 503; a pool that refuses to start turns an outage
     * into a crash-loop.
     */
    @Test
    void thePoolStartsWithoutADatabase() throws Exception {
        DataSource source = new TradeConfiguration()
                .dataSource("jdbc:mysql://127.0.0.1:1/trade", "trade", "trade");

        // Construction is the assertion: this line must not throw.
        try (Connection connection = source.getConnection()) {
            throw new AssertionError("a datasource with no server must not hand out a connection: "
                    + connection);
        } catch (SQLException expected) {
            // The refusal is the expected outcome; the timeout test below pins
            // how long it may take.
        } finally {
            close(source);
        }
    }

    /** Fails if a refused connect blocks for the driver's default timeout. */
    @Test
    void aRefusedConnectionFailsPromptly() {
        DataSource source = new TradeConfiguration()
                .dataSource("jdbc:mysql://127.0.0.1:1/trade", "trade", "trade");
        try {
            long started = System.nanoTime();
            assertThrows(SQLException.class, source::getConnection);
            Duration elapsed = Duration.ofNanos(System.nanoTime() - started);

            assertTrue(elapsed.toMillis() < 5_000,
                    "a refused connection took " + elapsed.toMillis() + " ms; the readiness probe waits 2 s");
        } finally {
            close(source);
        }
    }

    private static long serverConnections() throws SQLException {
        try (Connection admin = DriverManager.getConnection(
                        MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = admin.createStatement();
                ResultSet rows = statement.executeQuery("SHOW GLOBAL STATUS LIKE 'Connections'")) {
            rows.next();
            return Long.parseLong(rows.getString(2));
        }
    }

    private static void close(DataSource source) {
        if (source instanceof AutoCloseable closeable) {
            try {
                closeable.close();
            } catch (Exception ignored) {
                // Teardown only: a close failure is not what the test asserts.
            }
        }
    }

    /** Kept for the record: the list is what the drill measured, not an input. */
    static final List<String> MEASURED_BEFORE_FIX = List.of(
            "GET /api/cart  15 ms baseline, 6.0 s at 200 ms RTT",
            "POST /api/checkout  33 s at 200 ms RTT",
            "one cart read opened 5 MySQL connections",
            "one readiness probe opened 2 MySQL connections");
}
