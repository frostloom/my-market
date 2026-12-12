-- The reservation is the seckill order anchor: it now carries the buyer tenant,
-- its payment state and the paid/closed timestamps that payment and fulfilment
-- need. `released` remains the stock movement guard for old rows and releases.
ALTER TABLE seckill_reservation
    ADD COLUMN tenant_id BIGINT NOT NULL DEFAULT 0 COMMENT 'buyer tenant from the trusted command',
    ADD COLUMN status VARCHAR(24) NOT NULL DEFAULT 'PENDING_PAYMENT',
    ADD COLUMN paid_at TIMESTAMP NULL,
    ADD COLUMN closed_at TIMESTAMP NULL,
    ADD COLUMN closed_reason VARCHAR(32) NOT NULL DEFAULT '',
    ADD CONSTRAINT chk_seckill_reservation_status CHECK (
        status IN ('PENDING_PAYMENT', 'PAID', 'CLOSED')
    );

UPDATE seckill_reservation
SET status = 'CLOSED',
    closed_at = released_at,
    closed_reason = 'released'
WHERE released = 1;

CREATE INDEX idx_seckill_reservation_tenant_status
    ON seckill_reservation (tenant_id, status, created_at);

-- A completed seckill sale leaves the allocation's held bucket exactly once.
-- Without `sold`, a paid unit would either remain a permanent hold or disappear
-- from the allocation's conservation sum.
ALTER TABLE inventory_allocation
    ADD COLUMN sold BIGINT NOT NULL DEFAULT 0 COMMENT 'paid seckill units',
    DROP CHECK chk_allocation_held,
    ADD CONSTRAINT chk_allocation_held CHECK (
        held >= 0 AND returned >= 0 AND sold >= 0
        AND returned + held + sold <= quantity
    );

-- One payment per reservation. A double-clicked pay command returns this row;
-- a callback is matched to the provider trade number stored here.
CREATE TABLE seckill_payment_attempt (
    id                 BIGINT       NOT NULL AUTO_INCREMENT,
    order_id           BIGINT       NOT NULL,
    tenant_id          BIGINT       NOT NULL,
    provider           VARCHAR(32)  NOT NULL,
    provider_trade_no  VARCHAR(128) NOT NULL,
    amount_cents       BIGINT       NOT NULL,
    status             VARCHAR(16)  NOT NULL COMMENT 'PENDING / SUCCEEDED / FAILED',
    signature_verified BOOLEAN      NOT NULL DEFAULT FALSE,
    created_at         TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at         TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    UNIQUE KEY uk_seckill_payment_order (order_id),
    UNIQUE KEY uk_seckill_payment_trade (provider, provider_trade_no),
    CONSTRAINT chk_seckill_payment_amount CHECK (amount_cents > 0),
    CONSTRAINT chk_seckill_payment_status CHECK (
        status IN ('PENDING', 'SUCCEEDED', 'FAILED')
    )
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
