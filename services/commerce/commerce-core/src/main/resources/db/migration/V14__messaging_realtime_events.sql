-- Shared realtime delivery events for multi-replica Commerce Edge.
--
-- MySQL remains the durable message authority. Each Edge replica appends one
-- row per recipient after a message is committed and polls newer rows so a
-- socket connected to another replica still receives the best-effort push.
CREATE TABLE messaging_realtime_event (
    id           BIGINT      NOT NULL AUTO_INCREMENT,
    origin_id    VARCHAR(64) NOT NULL,
    subject_id   VARCHAR(64) NOT NULL,
    payload_json TEXT        NOT NULL,
    created_at_ms BIGINT     NOT NULL,
    PRIMARY KEY (id),
    KEY idx_messaging_realtime_created (created_at_ms)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
