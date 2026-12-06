-- Checkout, merchant orders, lines and fulfilment groups.
--
-- Everything a buyer agreed to is stored as an immutable snapshot: the offer
-- price, the shipping fee and each line's share of the total. A later price or
-- promotion change must not alter what was paid, and a refund is computed from
-- these rows rather than from the live catalog.
--
-- `allocation_cents` is the line's share of the checkout's payable amount. The
-- sum over a checkout's lines equals `payable_cents`; the checkout row stores
-- both so a reconciliation can compare them without re-deriving the split.

CREATE TABLE checkout (
    id            BIGINT      NOT NULL AUTO_INCREMENT,
    subject_id    VARCHAR(64) NOT NULL COMMENT 'Keycloak subject; the buyer',
    idem_key      VARCHAR(128) NOT NULL,
    payable_cents BIGINT      NOT NULL,
    shipping_method VARCHAR(32) NOT NULL,
    shipping_fee_cents BIGINT NOT NULL,
    status        VARCHAR(16) NOT NULL COMMENT 'PENDING_PAYMENT / PAID / CLOSED',
    created_at    TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    -- A retried confirm must return the original checkout, not create a second.
    UNIQUE KEY uk_checkout_idem (subject_id, idem_key),
    CONSTRAINT chk_checkout_payable CHECK (payable_cents >= 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE merchant_order (
    id            BIGINT      NOT NULL AUTO_INCREMENT,
    checkout_id   BIGINT      NOT NULL,
    shop_id       BIGINT      NOT NULL,
    payable_cents BIGINT      NOT NULL,
    status        VARCHAR(16) NOT NULL,
    created_at    TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_merchant_order_checkout (checkout_id),
    CONSTRAINT chk_merchant_order_payable CHECK (payable_cents >= 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The order line is the immutable snapshot. `allocated_cents` is what the line
-- contributed to the payable total; a refund reads it and never the catalog.
CREATE TABLE order_line (
    id                 BIGINT       NOT NULL AUTO_INCREMENT,
    checkout_id        BIGINT       NOT NULL,
    merchant_order_id  BIGINT       NOT NULL,
    sku_id             BIGINT       NOT NULL,
    product_id         BIGINT       NOT NULL,
    shop_id            BIGINT       NOT NULL,
    quantity           BIGINT       NOT NULL,
    unit_price_cents   BIGINT       NOT NULL,
    allocated_cents    BIGINT       NOT NULL,
    entitlement_plan_ref VARCHAR(128) NULL,
    created_at         TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_order_line_checkout (checkout_id),
    CONSTRAINT chk_order_line_positive CHECK (quantity > 0 AND allocated_cents >= 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- A fulfilment group is the unit a worker delivers as one. Physical goods are
-- shipped; AI credit is granted by Billing; a subscription is activated. They
-- are separate groups so a physical task never tries to post a credit.
CREATE TABLE fulfillment_group (
    id          BIGINT      NOT NULL AUTO_INCREMENT,
    checkout_id BIGINT      NOT NULL,
    kind        VARCHAR(16) NOT NULL COMMENT 'PHYSICAL / AI_CREDIT / SUBSCRIPTION',
    created_at  TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_fulfillment_group_checkout (checkout_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE fulfillment_group_line (
    group_id BIGINT NOT NULL,
    line_id  BIGINT NOT NULL,
    PRIMARY KEY (group_id, line_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The preview is stored so confirm can find it after a restart or on another
-- instance. `hash` covers the offers and the shipping choice; confirm re-reads
-- the live offer and refuses when the hash differs.
CREATE TABLE checkout_preview (
    id           BIGINT      NOT NULL AUTO_INCREMENT,
    subject_id   VARCHAR(64) NOT NULL,
    cart_version BIGINT      NOT NULL,
    hash         CHAR(64)    NOT NULL,
    payload_json JSON        NOT NULL COMMENT 'the preview lines and merchant orders as shown',
    expires_at   TIMESTAMP   NOT NULL,
    created_at   TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_preview_subject (subject_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
