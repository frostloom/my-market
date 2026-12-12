-- A paid seckill order can request a refund only while its one fulfilment
-- unit is still READY. The refund intent is durable before any channel call;
-- stock remains sold until the channel confirms the money is back.

ALTER TABLE seckill_reservation
    DROP CHECK chk_seckill_reservation_status,
    ADD COLUMN refunded_at TIMESTAMP NULL,
    ADD CONSTRAINT chk_seckill_reservation_status CHECK (
        status IN ('PENDING_PAYMENT', 'PAID', 'CLOSED', 'REFUNDING', 'REFUNDED')
    );

CREATE TABLE seckill_refund (
    id           BIGINT       NOT NULL AUTO_INCREMENT,
    order_id     BIGINT       NOT NULL,
    refund_ref   VARCHAR(128) NOT NULL,
    amount_cents BIGINT       NOT NULL,
    status       VARCHAR(16)  NOT NULL COMMENT 'REQUESTED / UNKNOWN / SUCCEEDED / FAILED',
    requested_at TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    refunded_at  TIMESTAMP    NULL,
    updated_at   TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    UNIQUE KEY uk_seckill_refund_order (order_id),
    UNIQUE KEY uk_seckill_refund_ref (refund_ref),
    CONSTRAINT chk_seckill_refund_amount CHECK (amount_cents > 0),
    CONSTRAINT chk_seckill_refund_status CHECK (
        status IN ('REQUESTED', 'UNKNOWN', 'SUCCEEDED', 'FAILED')
    )
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
