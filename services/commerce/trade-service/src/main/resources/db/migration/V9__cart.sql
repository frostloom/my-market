-- The buyer's cart.
--
-- A cart is one row per buyer plus one row per SKU. The buyer is the verified
-- subject; the cart's version is what a checkout preview binds to, so every
-- command that changes a line moves it. `cart_line_command` is what makes a
-- retried add one change: the client's command key is recorded, and the same
-- key is not applied twice.
--
-- A line carries the SKU's product and shop as it was when added, so the
-- preview can price it without re-reading the catalog for ownership. The price
-- itself is never stored here: it is read at preview time and frozen in the
-- checkout, which is where the buyer's agreement lives.

CREATE TABLE cart (
    subject_id VARCHAR(64) NOT NULL,
    version    BIGINT      NOT NULL DEFAULT 0,
    updated_at TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (subject_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE cart_line (
    id         BIGINT      NOT NULL AUTO_INCREMENT,
    subject_id VARCHAR(64) NOT NULL,
    sku_id     BIGINT      NOT NULL,
    product_id BIGINT      NOT NULL,
    shop_id    BIGINT      NOT NULL,
    quantity   INT         NOT NULL,
    created_at TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    -- One SKU is one line; a second add merges into this row.
    UNIQUE KEY uk_cart_line_sku (subject_id, sku_id),
    CONSTRAINT chk_cart_line_quantity CHECK (quantity > 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The client command key, per buyer. A retried add with the same key is a
-- no-op; a new key is a new change, so clicking add twice sums the quantity.
CREATE TABLE cart_line_command (
    subject_id VARCHAR(64)  NOT NULL,
    idem_key   VARCHAR(128) NOT NULL,
    created_at TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (subject_id, idem_key)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- Checkout ids come from a sequence, not from MAX(id)+1: two concurrent
-- confirms must not derive the same id, and a preview id must never be reused
-- by a checkout that was later deleted.
CREATE TABLE checkout_id_seq (
    id BIGINT NOT NULL AUTO_INCREMENT,
    PRIMARY KEY (id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
