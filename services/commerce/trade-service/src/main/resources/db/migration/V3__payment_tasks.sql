-- Payment attempts, the outbox, inbox deduplication and order deadlines.
--
-- The provider callback is the one input this service does not control, so the
-- tables here are shaped around replay: every write is conditional on the state
-- it expects to find, and every retry either returns the stored result or is
-- refused. A read-then-write in Java would let two concurrent callbacks both
-- see PENDING and both settle.

-- The quote a buyer agreed to, as a monotonic version on the checkout. A
-- payment binds to this number; a stale quote is refused rather than settled at
-- a price the checkout has since replaced. Confirm writes it.
ALTER TABLE checkout ADD COLUMN quote_version BIGINT NOT NULL DEFAULT 0;

CREATE TABLE payment_attempt (
    id            BIGINT       NOT NULL AUTO_INCREMENT,
    checkout_id   BIGINT       NOT NULL,
    subject_id    VARCHAR(64)  NOT NULL COMMENT 'Keycloak subject of the buyer',
    idem_key      VARCHAR(128) NOT NULL COMMENT 'the buyer''s pay command',
    amount_cents  BIGINT       NOT NULL,
    quote_version BIGINT       NOT NULL COMMENT 'the quote the buyer agreed to',
    provider      VARCHAR(32)  NULL,
    status        VARCHAR(24)  NOT NULL COMMENT 'CREATED / PENDING / SUCCEEDED / FAILED / CANCELLED',
    version       BIGINT       NOT NULL DEFAULT 0,
    created_at    TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at    TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    -- A double-clicked pay button returns the attempt it already opened.
    UNIQUE KEY uk_payment_idem (subject_id, idem_key),
    KEY idx_payment_checkout (checkout_id),
    CONSTRAINT chk_payment_amount CHECK (amount_cents >= 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- One row per checkout: a second begin-payment must not schedule a second
-- deadline that could close the order while the first is still being paid.
CREATE TABLE payment_deadline_task (
    id           BIGINT      NOT NULL AUTO_INCREMENT,
    checkout_id  BIGINT      NOT NULL,
    due_at       TIMESTAMP   NOT NULL,
    status       VARCHAR(16) NOT NULL COMMENT 'PENDING / DONE / FAILED',
    generation   BIGINT      NOT NULL DEFAULT 1 COMMENT 'the current lease; only it may act',
    attempts     INT         NOT NULL DEFAULT 0,
    poisoned     BOOLEAN     NOT NULL DEFAULT FALSE,
    created_at   TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    UNIQUE KEY uk_deadline_checkout (checkout_id),
    KEY idx_deadline_due (status, due_at),
    CONSTRAINT chk_deadline_attempts CHECK (attempts >= 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The outbox is the durable intent. RocketMQ accepting a message is not
-- business completion: the row stays PENDING until the broker acknowledges it,
-- so a send whose outcome is unknown is retried with the same event id.
CREATE TABLE outbox_event (
    id           BIGINT      NOT NULL AUTO_INCREMENT,
    event_id     CHAR(64)    NOT NULL COMMENT 'stable id: a re-send reproduces it',
    event_type   VARCHAR(64) NOT NULL,
    aggregate_id BIGINT      NOT NULL,
    payload      JSON        NOT NULL,
    status       VARCHAR(16) NOT NULL COMMENT 'PENDING / SENT',
    attempts     INT         NOT NULL DEFAULT 0,
    created_at   TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    sent_at      TIMESTAMP   NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_outbox_event (event_id),
    KEY idx_outbox_pending (status, id),
    CONSTRAINT chk_outbox_attempts CHECK (attempts >= 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- At-least-once delivery means a consumer can see the same event twice. The
-- inbox records which event ids have been applied so the second delivery is a
-- no-op rather than a second grant or a second ship.
CREATE TABLE inbox_event (
    event_id    CHAR(64)    NOT NULL,
    consumer    VARCHAR(64) NOT NULL,
    received_at TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (event_id, consumer)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
