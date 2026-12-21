-- The coupon compensation rule frozen with the purchase and the after-sale
-- intent that confirms it.
--
-- The template's rule is copied to checkout_coupon at confirm, so a later
-- template edit cannot change what an order is owed. A successful refund
-- writes one row per coupon with the frozen rule and whether the checkout was
-- fully refunded; compensation is then confirmed by the coupon ledger
-- independently of the refund's SUCCEEDED state. Rows left PENDING are retried
-- by the sweep until the ledger answers.

ALTER TABLE checkout_coupon
    ADD COLUMN compensable BOOLEAN NOT NULL DEFAULT FALSE
        COMMENT 'frozen at confirm: replacement allowed on a full refund';

CREATE TABLE after_sale_coupon_compensation (
    refund_id             BIGINT      NOT NULL,
    checkout_id           BIGINT      NOT NULL,
    coupon_id             BIGINT      NOT NULL,
    frozen_compensable    BOOLEAN     NOT NULL COMMENT 'the rule frozen with the checkout',
    full_refund           BOOLEAN     NOT NULL COMMENT 'whether every unit of the checkout was refunded',
    status                VARCHAR(16) NOT NULL COMMENT 'PENDING / ISSUED / NOT_ALLOWED',
    replacement_coupon_id BIGINT      NULL,
    detail                VARCHAR(255) NULL,
    created_at            TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at            TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (refund_id, coupon_id),
    KEY idx_after_sale_coupon_comp_status (status)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
