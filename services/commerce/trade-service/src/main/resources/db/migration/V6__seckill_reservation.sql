-- The seckill reservation: Go's accepted reservation, materialised in Trade.
--
-- Go owns only what Trade allocated (V1's `inventory_allocation`). This table
-- is Trade's record that a reservation became an order: the reservation id is
-- unique, so a redelivered RocketMQ command returns the original order, and
-- the row is the idempotency anchor a release or a reconciliation reads.
--
-- `released` is a flag, not a deleted row. A release returns the unit to the
-- allocation; the order keeps its identity, so a late release for an already
-- released reservation is a no-op rather than a second credit.
--
-- `order_id` is this table's own primary key: a seckill order has no checkout
-- row (Go sold it, not a cart), so the reservation row *is* the order anchor
-- that payment and fulfilment point at.

CREATE TABLE seckill_reservation (
    order_id           BIGINT      NOT NULL AUTO_INCREMENT,
    reservation_id     VARCHAR(64) NOT NULL COMMENT 'Go''s voucher; the deduplicator',
    allocation_id      BIGINT      NOT NULL COMMENT 'the allocation the unit came from',
    activity_id        BIGINT      NOT NULL,
    sku_id             BIGINT      NOT NULL,
    quantity           BIGINT      NOT NULL,
    seckill_price_cent BIGINT      NOT NULL COMMENT 'frozen at acceptance',
    ordinary_price_cent BIGINT     NOT NULL,
    promotion_version  BIGINT      NOT NULL,
    accepted_at_ms     BIGINT      NOT NULL,
    released           TINYINT(1)  NOT NULL DEFAULT 0,
    released_at        TIMESTAMP   NULL,
    created_at         TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (order_id),
    -- The command is at-least-once; this is what makes the second delivery a
    -- read of the first order instead of a second one.
    UNIQUE KEY uk_seckill_reservation (reservation_id),
    KEY idx_seckill_reservation_allocation (allocation_id),
    KEY idx_seckill_reservation_activity (activity_id),
    CONSTRAINT chk_seckill_reservation_positive CHECK (quantity > 0
        AND seckill_price_cent >= 0 AND ordinary_price_cent >= 0),
    CONSTRAINT chk_seckill_reservation_release CHECK (released = 0 OR released_at IS NOT NULL)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The allocation now carries its own held count and activity id.
--
-- `held` is stock a live reservation owns; `returned` (V1) is stock that came
-- back. The three numbers reconcile at every moment:
--
--   quantity = held + returned + still-sellable
--
-- and the campaign end moves the still-sellable part to the ordinary bucket.
-- Keeping `held` on the row makes the reserve a single conditional update:
-- two concurrent commands for the last unit cannot both match.
ALTER TABLE inventory_allocation
    ADD COLUMN activity_id BIGINT NULL COMMENT 'the campaign this allocation serves',
    ADD COLUMN held BIGINT NOT NULL DEFAULT 0 COMMENT 'stock a live reservation owns',
    ADD CONSTRAINT chk_allocation_held CHECK (held >= 0 AND returned + held <= quantity);
