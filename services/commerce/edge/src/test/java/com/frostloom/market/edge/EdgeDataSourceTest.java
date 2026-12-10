package com.frostloom.market.edge;

import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.edge.merchant.MerchantConfiguration;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Duration;
import javax.sql.DataSource;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;

/**
 * The edge's datasource must be a pool.
 *
 * <p>The same defect the trade service had: a {@code DriverManagerDataSource}
 * opens a connection per call and closes it again, so every catalog read, every
 * membership check and every messaging write paid a TCP connect and an auth
 * handshake. On a link with real latency that is the difference between a page
 * and a timeout — and the edge is the page.
 */
class EdgeDataSourceTest {

    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    static {
        MYSQL.start();
    }

    /** Fails if each catalog read dials the database again. */
    @Test
    void oneConnectionServesManyRequests() throws Exception {
        DataSource source = new MerchantConfiguration()
                .dataSource(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        try {
            try (Connection warmUp = source.getConnection()) {
                assertTrue(warmUp.isValid(1));
            }
            long before = serverConnections();
            for (int i = 0; i < 5; i++) {
                try (Connection connection = source.getConnection();
                        Statement statement = connection.createStatement();
                        ResultSet rows = statement.executeQuery("SELECT 1")) {
                    assertTrue(rows.next());
                }
            }

            assertTrue(serverConnections() - before <= 1,
                    "five sequential uses opened more than one new MySQL connection: the edge datasource is not pooled");
        } finally {
            close(source);
        }
    }

    /** Fails if the edge refuses to boot with MySQL down. */
    @Test
    void thePoolStartsWithoutADatabase() {
        DataSource source = new MerchantConfiguration()
                .dataSource("jdbc:mysql://127.0.0.1:1/commerce", "commerce", "commerce");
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
                // Teardown only.
            }
        }
    }

}
