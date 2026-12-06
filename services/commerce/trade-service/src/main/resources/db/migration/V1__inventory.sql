-- The authoritative inventory ledger.
--
-- Stock lives in named buckets that sum to a traceable total:
--
--   ordinary_available + seckill_allocated + order_reserved + sold = traceable_total
--
-- The total is a column, not a sum, so the database can refuse an update that
-- would change it. Every movement is a conditional UPDATE that both checks the
-- source bucket has enough and re-checks the total in the same statement; a
-- check-then-act in the application would let two concurrent reservations read
-- the same available count and both succeed.
--
-- `returned` is a movement counter, not a bucket: a returned unit goes back to
-- ordinary_available and increments the counter, so the counter answers "how
-- many came back" without changing the conservation sum.

CREATE TABLE inventory_ledger (
    sku_id             BIGINT   NOT NULL,
    ordinary_available BIGINT   NOT NULL DEFAULT 0,
    seckill_allocated  BIGINT   NOT NULL DEFAULT 0,
    order_reserved     BIGINT   NOT NULL DEFAULT 0,
    sold               BIGINT   NOT NULL DEFAULT 0,
    returned           BIGINT   NOT NULL DEFAULT 0 COMMENT 'movement counter, not a bucket',
    traceable_total    BIGINT   NOT NULL DEFAULT 0,
    version            BIGINT   NOT NULL DEFAULT 0,
    updated_at         TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (sku_id),
    -- No bucket may go negative: a negative available count is a stock-out that
    -- the reserve path should have refused, and a negative allocated count is a
    -- return larger than the allocation.
    CONSTRAINT chk_ledger_non_negative CHECK (
        ordinary_available >= 0 AND seckill_allocated >= 0
        AND order_reserved >= 0 AND sold >= 0 AND returned >= 0
        AND traceable_total >= 0),
    -- Conservation, enforced by the database. An application bug that moves a
    -- unit without a matching counter-movement cannot commit.
    CONSTRAINT chk_ledger_conserved CHECK (
        ordinary_available + seckill_allocated + order_reserved + sold = traceable_total)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- A reservation is one buyer's claim on a quantity of one SKU.
--
-- `idem_key` is unique per (owner_type, owner_id): a retried request must
-- return the original reservation rather than take a second unit. The status
-- and version columns make commit/release a conditional transition, so a
-- commit that races a release loses at the version check instead of both
-- moving stock.
CREATE TABLE inventory_reservation (
    id         BIGINT      NOT NULL AUTO_INCREMENT,
    sku_id     BIGINT      NOT NULL,
    quantity   BIGINT      NOT NULL,
    owner_type VARCHAR(16) NOT NULL COMMENT 'CUSTOMER / SECKILL / SYSTEM',
    owner_id   BIGINT      NOT NULL,
    idem_key   VARCHAR(128) NOT NULL,
    status     VARCHAR(16) NOT NULL COMMENT 'HELD / COMMITTED / RELEASED',
    version    BIGINT      NOT NULL DEFAULT 0,
    created_at TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    UNIQUE KEY uk_reservation_idem (owner_type, owner_id, idem_key),
    KEY idx_reservation_sku_status (sku_id, status),
    CONSTRAINT chk_reservation_positive CHECK (quantity > 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- Stock allocated to a seckill campaign. Go Seckill may only use stock named by
-- one of these rows; Java Trade keeps the allocation as the authority, and when
-- the activity ends the remainder returns along the original allocation.
CREATE TABLE inventory_allocation (
    id          BIGINT      NOT NULL AUTO_INCREMENT,
    sku_id      BIGINT      NOT NULL,
    quantity    BIGINT      NOT NULL COMMENT 'originally allocated',
    returned    BIGINT      NOT NULL DEFAULT 0 COMMENT 'returned to ordinary_available so far',
    campaign_ref VARCHAR(128) NOT NULL,
    idem_key    VARCHAR(128) NOT NULL,
    created_at  TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    UNIQUE KEY uk_allocation_idem (idem_key),
    KEY idx_allocation_sku (sku_id),
    CONSTRAINT chk_allocation_bounds CHECK (quantity > 0 AND returned >= 0 AND returned <= quantity)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
