package com.frostloom.market.core;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.InputStream;
import java.io.OutputStream;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.Statement;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.GenericContainer;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;
import org.testcontainers.utility.DockerImageName;

/**
 * The Testcontainers harness this module's later tasks will build on.
 *
 * <p>It starts the two services every Commerce deployable eventually needs —
 * MySQL and Redis — and proves both actually answer over the network, not just
 * that a container reported "running". A harness that has never spoken the
 * protocol is not one.
 *
 * <p>Images are pinned to the versions the plan names, so a harness that passes
 * locally passes in CI.
 */
@Testcontainers
class TestcontainersHarnessTest {

    private static final DockerImageName MYSQL = DockerImageName.parse("mysql:8.0.40");
    private static final DockerImageName REDIS = DockerImageName.parse("redis:7");

    @Container
    private static final MySQLContainer<?> MYSQL_CONTAINER =
            new MySQLContainer<>(MYSQL).withDatabaseName("commerce").withUsername("commerce");

    @Container
    @SuppressWarnings("resource") // closed by the Testcontainers extension
    private static final GenericContainer<?> REDIS_CONTAINER =
            new GenericContainer<>(REDIS).withExposedPorts(6379);

    @Test
    void mysqlIsReachableAndServesTheConfiguredDatabase() throws Exception {
        try (Connection connection = DriverManager.getConnection(
                MYSQL_CONTAINER.getJdbcUrl(), MYSQL_CONTAINER.getUsername(), MYSQL_CONTAINER.getPassword());
             Statement statement = connection.createStatement();
             ResultSet result = statement.executeQuery("select database()")) {

            assertTrue(result.next(), "select database() returned no row");
            assertEquals("commerce", result.getString(1));
        }
    }

    /**
     * Sends the Redis inline {@code PING} command and expects {@code +PONG}.
     * Speaking the protocol is the point: a mapped port that nothing listens on
     * would still satisfy an "is the container up" assertion.
     */
    @Test
    void redisAnswersPing() throws Exception {
        try (Socket socket = new Socket(REDIS_CONTAINER.getHost(), REDIS_CONTAINER.getMappedPort(6379))) {
            socket.setSoTimeout(5_000);
            OutputStream out = socket.getOutputStream();
            out.write("PING\r\n".getBytes(StandardCharsets.US_ASCII));
            out.flush();

            InputStream in = socket.getInputStream();
            byte[] reply = new byte[16];
            int read = in.read(reply);
            String text = new String(reply, 0, Math.max(read, 0), StandardCharsets.US_ASCII);

            assertTrue(text.startsWith("+PONG"), "unexpected Redis reply: " + text);
        }
    }
}
