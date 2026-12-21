package com.frostloom.market.edge.messaging;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.util.HexFormat;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.dao.DataAccessResourceFailureException;
import org.springframework.jdbc.core.JdbcTemplate;

/** MySQL-backed ticket store so any Edge replica can consume a ticket once. */
final class JdbcMessagingTicketStore implements MessagingTicketStore {

    private final DataSource dataSource;
    private final JdbcTemplate jdbc;

    JdbcMessagingTicketStore(DataSource dataSource) {
        this.dataSource = dataSource;
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public void deleteExpired(long nowMillis) {
        jdbc.update("DELETE FROM messaging_socket_ticket WHERE expires_at_ms <= ?", nowMillis);
    }

    @Override
    public void save(String ticket, String subjectId, long expiresAtMillis) {
        jdbc.update(
                "INSERT INTO messaging_socket_ticket (ticket_hash, subject_id, expires_at_ms)"
                        + " VALUES (?, ?, ?)",
                hash(ticket), subjectId, expiresAtMillis);
    }

    @Override
    public Optional<StoredTicket> consume(String ticket) {
        String ticketHash = hash(ticket);
        try (Connection connection = dataSource.getConnection()) {
            boolean autoCommit = connection.getAutoCommit();
            connection.setAutoCommit(false);
            try {
                StoredTicket found = null;
                try (PreparedStatement select = connection.prepareStatement(
                        "SELECT subject_id, expires_at_ms FROM messaging_socket_ticket"
                                + " WHERE ticket_hash = ? FOR UPDATE")) {
                    select.setString(1, ticketHash);
                    try (ResultSet row = select.executeQuery()) {
                        if (row.next()) {
                            found = new StoredTicket(row.getString(1), row.getLong(2));
                        }
                    }
                }
                if (found == null) {
                    connection.rollback();
                    return Optional.empty();
                }
                try (PreparedStatement delete = connection.prepareStatement(
                        "DELETE FROM messaging_socket_ticket WHERE ticket_hash = ?")) {
                    delete.setString(1, ticketHash);
                    delete.executeUpdate();
                }
                connection.commit();
                return Optional.of(found);
            } catch (SQLException failure) {
                connection.rollback();
                throw failure;
            } finally {
                try {
                    connection.setAutoCommit(autoCommit);
                } catch (SQLException ignored) {
                    // The connection is being closed immediately after.
                }
            }
        } catch (SQLException failure) {
            throw new DataAccessResourceFailureException("cannot consume messaging ticket", failure);
        }
    }

    private static String hash(String ticket) {
        try {
            byte[] digest = MessageDigest.getInstance("SHA-256")
                    .digest(ticket.getBytes(StandardCharsets.UTF_8));
            return HexFormat.of().formatHex(digest);
        } catch (NoSuchAlgorithmException impossible) {
            throw new IllegalStateException(impossible);
        }
    }
}
