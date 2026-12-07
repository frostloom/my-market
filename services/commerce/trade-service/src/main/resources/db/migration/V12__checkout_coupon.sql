-- The coupon discount a checkout was sold at.
--
-- The amount is frozen here, not recomputed at payment: the quote a payment
-- binds to must be the discounted one, and a checkout that only remembered
-- its coupons would charge full price to a buyer who was promised a discount.
-- The coupon rows are the link back to the ledger that paid for it; they are a
-- record, not a foreign key, because the ledger is another authority's table.

ALTER TABLE checkout
    ADD COLUMN discount_cents BIGINT NOT NULL DEFAULT 0
        COMMENT 'what coupons took off the payable amount';

CREATE TABLE checkout_coupon (
    checkout_id BIGINT NOT NULL,
    coupon_id   BIGINT NOT NULL,
    PRIMARY KEY (checkout_id, coupon_id),
    KEY idx_checkout_coupon_coupon (coupon_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
