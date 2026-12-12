-- Refund execution is a leased sweep. `seckill_refund` is the durable task;
-- an outbox message only wakes the worker sooner and is never the authority.

ALTER TABLE seckill_refund
    ADD COLUMN attempts      INT        NOT NULL DEFAULT 0,
    ADD COLUMN next_run_at   TIMESTAMP  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    ADD COLUMN lease_owner   VARCHAR(64) NULL,
    ADD COLUMN lease_until   TIMESTAMP  NULL,
    ADD COLUMN last_error    VARCHAR(512) NULL,
    ADD KEY idx_seckill_refund_due (status, next_run_at, id);

-- A refunded sale leaves the `sold` bucket, but must not become campaign stock
-- again: it returns to ordinary availability and is excluded from campaign-end
-- remainder calculations.
ALTER TABLE inventory_allocation
    ADD COLUMN refunded BIGINT NOT NULL DEFAULT 0 COMMENT 'refunded seckill units',
    DROP CHECK chk_allocation_held,
    ADD CONSTRAINT chk_allocation_held CHECK (
        held >= 0 AND returned >= 0 AND sold >= 0 AND refunded >= 0
        AND held + sold + refunded <= quantity
    );
