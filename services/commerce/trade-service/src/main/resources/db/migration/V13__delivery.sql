-- A delivery's own record, separate from its shipment.
--
-- A physical unit is SHIPPED when the carrier accepts the parcel, and DELIVERED
-- only when the carrier confirms it reached the buyer. Until this table existed
-- nothing ever wrote DELIVERED for a physical task, so a review's entitlement —
-- keyed by a delivered line — could never be granted for the goods this release
-- actually sells.
--
-- The confirmation is a command with its own key: a redelivered carrier event
-- returns the original row instead of marking the unit twice, and the state
-- transition is conditional on the unit still being SHIPPED so a late event
-- cannot reopen a cancelled order.
CREATE TABLE delivery (
    id             BIGINT       NOT NULL AUTO_INCREMENT,
    order_id       BIGINT       NOT NULL,
    line_id        BIGINT       NOT NULL,
    task_id        BIGINT       NOT NULL,
    carrier_ref    VARCHAR(128) NOT NULL COMMENT 'what the carrier gave to trace the parcel',
    confirmed_by   VARCHAR(64)  NOT NULL COMMENT 'the subject that confirmed receipt',
    command_key    VARCHAR(128) NOT NULL COMMENT 'the confirm command; the deduplicator',
    created_at     TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    -- One delivery per line, and a retried confirm returns the original.
    UNIQUE KEY uk_delivery_line (order_id, line_id),
    UNIQUE KEY uk_delivery_command (order_id, line_id, command_key),
    KEY idx_delivery_task (task_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
