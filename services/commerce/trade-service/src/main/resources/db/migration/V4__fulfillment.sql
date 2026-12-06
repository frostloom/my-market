-- Fulfilment tasks, their immutable execution payloads and effect state.
--
-- A task is captured before its external call and never re-captured: the
-- payload is what Trade intended, so a later edit to the mutable row cannot
-- change what a retry replays. The state column is what makes "unknown" a real
-- state rather than an exception the worker forgets — an external call may have
-- committed, and the only safe retry carries the same reference.

-- One task per order line. The unique key is what makes scheduling idempotent:
-- a payment re-application must not create a second task for the same line.
CREATE TABLE fulfillment_task (
    id            BIGINT       NOT NULL AUTO_INCREMENT,
    group_id      BIGINT       NOT NULL,
    order_id      BIGINT       NOT NULL,
    line_id       BIGINT       NOT NULL,
    kind          VARCHAR(16)  NOT NULL COMMENT 'AI_CREDIT / SUBSCRIPTION / PHYSICAL',
    quantity      BIGINT       NOT NULL,
    amount_cents  BIGINT       NOT NULL DEFAULT 0 COMMENT 'the credit to grant; 0 for other kinds',
    plan_id       BIGINT       NOT NULL DEFAULT 0 COMMENT 'the subscription plan; 0 for other kinds',
    tenant_id     BIGINT       NOT NULL DEFAULT 0 COMMENT 'the Billing tenant the grant targets',
    state         VARCHAR(16)  NOT NULL COMMENT 'READY / EXECUTING / RESULT_UNKNOWN / SHIPPED / DELIVERED / CANCELLED / FAILED',
    attempts      INT          NOT NULL DEFAULT 0,
    version       BIGINT       NOT NULL DEFAULT 0,
    created_at    TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at    TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    UNIQUE KEY uk_fulfillment_task_line (order_id, line_id),
    KEY idx_fulfillment_task_group (group_id),
    KEY idx_fulfillment_task_state (state),
    CONSTRAINT chk_fulfillment_task_amount CHECK (amount_cents >= 0 AND quantity > 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The immutable execution payload. Written once, before the external call; the
-- executor reads it on every retry instead of the task row's mutable kind.
CREATE TABLE fulfillment_execution (
    task_id       BIGINT       NOT NULL,
    kind          VARCHAR(16)  NOT NULL,
    ref           VARCHAR(96)  NOT NULL COMMENT 'the canonical ref Billing keys on',
    amount_cents  BIGINT       NOT NULL DEFAULT 0,
    plan_id       BIGINT       NOT NULL DEFAULT 0,
    tenant_id     BIGINT       NOT NULL DEFAULT 0,
    captured_at   TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (task_id),
    UNIQUE KEY uk_fulfillment_execution_ref (ref)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- What the external call actually produced, per task.
--
-- `delivered_cents` is what Billing confirmed it granted; `reversed_cents` is
-- what it actually gave back on a reversal, which may be less than was asked
-- because the buyer can spend the balance in between. Recording the requested
-- amount here would make the ledger disagree with the funds authority.
CREATE TABLE fulfillment_effect (
    task_id          BIGINT      NOT NULL,
    delivered_cents  BIGINT      NOT NULL DEFAULT 0,
    reversed_cents   BIGINT      NOT NULL DEFAULT 0,
    shipment_ref     VARCHAR(128) NULL,
    updated_at       TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (task_id),
    CONSTRAINT chk_fulfillment_effect_non_negative CHECK (delivered_cents >= 0 AND reversed_cents >= 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The Billing tenant an AI line's grant targets. It comes from Billing's
-- confirmed beneficiary relationship at confirm time, never from a client
-- field; a line with none cannot be scheduled for an AI grant.
ALTER TABLE order_line
    ADD COLUMN beneficiary_workspace_id BIGINT NULL COMMENT 'the Billing tenant an AI line credits';

-- The group's own state, separate from its units: a group is complete only when
-- every one of its units has a terminal result.
ALTER TABLE fulfillment_group
    ADD COLUMN status VARCHAR(16) NOT NULL DEFAULT 'READY' COMMENT 'READY / DELIVERED / CANCELLED',
    ADD COLUMN completed_at TIMESTAMP NULL;
