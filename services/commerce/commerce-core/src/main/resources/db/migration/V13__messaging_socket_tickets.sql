-- One-time WebSocket handshake tickets shared by every Edge replica.
-- The primary key is the SHA-256 of the bearer ticket so a database read cannot
-- replay a ticket; expiry bounds each row to the 60-second ticket lifetime.
CREATE TABLE messaging_socket_ticket (
    ticket_hash   CHAR(64)    NOT NULL,
    subject_id    VARCHAR(64) NOT NULL,
    expires_at_ms BIGINT      NOT NULL,
    PRIMARY KEY (ticket_hash),
    KEY idx_messaging_socket_ticket_expires (expires_at_ms)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
