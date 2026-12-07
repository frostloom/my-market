-- Leasing for the fulfilment worker.
--
-- A wake-up message is a hint, never the decision: the row's state, its due
-- time and the lease generation decide. A worker claims a unit with a
-- conditional update, so two workers cannot run the same external call, and a
-- crashed worker's lease expires so another can resume it with the same stable
-- reference. The reference is what makes that resumption safe — Billing keys on
-- it, so a replay converges instead of granting twice.

ALTER TABLE fulfillment_task
    ADD COLUMN next_run_at  TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP
        COMMENT 'when this unit may next be attempted',
    ADD COLUMN lease_owner  VARCHAR(64)  NULL COMMENT 'the worker currently executing it',
    ADD COLUMN lease_until  TIMESTAMP    NULL COMMENT 'when that claim expires',
    ADD COLUMN last_error   VARCHAR(512) NULL COMMENT 'why the last attempt did not finish';

-- The sweep's access path: open units, soonest due first.
CREATE INDEX idx_fulfillment_task_due ON fulfillment_task (state, next_run_at, id);

-- A message whose body cannot be acted on, kept so an operator can see it.
-- Only identity, a digest and a reason are stored: the raw body may carry a
-- buyer's data, and a failure log is not a place to keep it.
CREATE TABLE inbox_failure (
    id          BIGINT       NOT NULL AUTO_INCREMENT,
    topic       VARCHAR(128) NOT NULL,
    message_id  VARCHAR(128) NOT NULL,
    event_id    VARCHAR(128) NULL,
    payload_sha VARCHAR(64)  NOT NULL COMMENT 'sha256 of the raw body, hex',
    payload_len INT          NOT NULL COMMENT 'raw body length in bytes',
    reason      VARCHAR(512) NOT NULL,
    created_at  TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    UNIQUE KEY uk_inbox_failure (topic, message_id),
    KEY idx_inbox_failure_created (created_at)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
