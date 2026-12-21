package com.frostloom.market.edge.messaging;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.Statement;
import java.util.Optional;
import javax.sql.DataSource;
import org.junit.jupiter.api.Test;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Socket tickets live in shared MySQL storage: a ticket issued by one Edge
 * replica can be consumed exactly once by any other replica.
 */
@Testcontainers
class MessagingTicketStoreTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    @Test
    void aTicketIssuedByOneReplicaIsConsumedOnceByAnother() throws Exception {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            String sql;
            try (InputStream stream = MessagingTicketStoreTest.class
                    .getClassLoader().getResourceAsStream("db/migration/V13__messaging_socket_tickets.sql")) {
                if (stream == null) {
                    throw new IllegalStateException("V13 migration is missing from the test classpath");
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
        MessagingTicketService replicaA = new MessagingTicketService(new JdbcMessagingTicketStore(dataSource));
        MessagingTicketService replicaB = new MessagingTicketService(new JdbcMessagingTicketStore(dataSource));

        String ticket = replicaA.issue("buyer-1").ticket();

        assertEquals(Optional.of("buyer-1"), replicaB.consume(ticket));
        assertTrue(replicaA.consume(ticket).isEmpty(), "a consumed ticket cannot be replayed on another replica");
        assertTrue(replicaB.consume(ticket).isEmpty());
    }
}
