-- After-sale requests and their refund budget.
--
-- A line's quantity and paid amount are a budget, and every request against it
-- occupies both until it succeeds or is rejected. The budget cannot be a
-- read-then-insert in Java: two concurrent requests would both see the same
-- remaining units and both pass a check only one should. So the request row is
-- inserted and its quantity counted in one transaction, and the counter read
-- under a row lock.

CREATE TABLE after_sale_request (
    id             BIGINT       NOT NULL AUTO_INCREMENT,
    line_id        BIGINT       NOT NULL,
    subject_id     VARCHAR(64)  NOT NULL COMMENT 'the buyer, from the auth context',
    shop_id        BIGINT       NOT NULL,
    quantity       INT          NOT NULL COMMENT 'units this request occupies',
    reason         VARCHAR(255) NOT NULL,
    refund_cents   BIGINT       NOT NULL COMMENT 'the sum of this quantity''s units, from the snapshot',
    status         VARCHAR(24)  NOT NULL COMMENT 'REQUESTED / REFUNDING / REFUND_UNKNOWN / SUCCEEDED / REJECTED / CANCELLED',
    version        BIGINT       NOT NULL DEFAULT 0,
    generation     BIGINT       NOT NULL DEFAULT 1 COMMENT 'the execution lease; only it may submit',
    reversed_cents BIGINT       NOT NULL DEFAULT 0 COMMENT 'what Billing actually gave back',
    created_at     TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at     TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    -- A retried buyer command must return the original request, not reserve again.
    UNIQUE KEY uk_after_sale_command (subject_id, line_id, reason, quantity),
    KEY idx_after_sale_line (line_id),
    KEY idx_after_sale_status (status),
    CONSTRAINT chk_after_sale_quantity CHECK (quantity > 0 AND refund_cents >= 0
        AND reversed_cents >= 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The line's budget, as a counter the reservation locks.
--
-- Keeping it as its own row rather than a SUM over requests makes the
-- conditional update possible: `remaining >= ?` is evaluated by the database
-- under the row lock, so two concurrent reservations cannot both succeed.
CREATE TABLE after_sale_budget (
    line_id         BIGINT NOT NULL,
    line_quantity   INT    NOT NULL,
    line_paid_cents BIGINT NOT NULL,
    reserved_units  INT    NOT NULL DEFAULT 0 COMMENT 'pending or in-flight, not yet released',
    refunded_units  INT    NOT NULL DEFAULT 0,
    PRIMARY KEY (line_id),
    CONSTRAINT chk_after_sale_budget CHECK (reserved_units >= 0 AND refunded_units >= 0
        AND reserved_units + refunded_units <= line_quantity)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The refund channel's submission, recorded separately from the request.
--
-- The channel's own reference is the idempotency key; a retry after an unknown
-- outcome carries the same reference, so the channel returns the original
-- refund instead of making a second.
CREATE TABLE after_sale_refund (
    request_id    BIGINT       NOT NULL,
    refund_ref    VARCHAR(96)  NOT NULL COMMENT 'the stable channel key',
    amount_cents  BIGINT       NOT NULL,
    status        VARCHAR(16)  NOT NULL COMMENT 'SUBMITTED / UNKNOWN / REFUNDED',
    attempts      INT          NOT NULL DEFAULT 0,
    submitted_at  TIMESTAMP    NULL,
    PRIMARY KEY (request_id),
    UNIQUE KEY uk_after_sale_refund_ref (refund_ref)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
