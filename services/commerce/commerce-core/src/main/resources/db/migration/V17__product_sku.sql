-- Multi-option product variants (SKUs).
--
-- Every product has at least one SKU. Existing products keep their product id
-- as the SKU id so the price book and inventory ledger rows written before
-- variants existed stay attached to the same offer. New products insert their
-- default SKU with the same explicit id; additional variants get their own
-- generated ids and prices / stock keyed by that sku_id.

CREATE TABLE product_sku (
    sku_id          BIGINT       NOT NULL,
    product_id      BIGINT       NOT NULL,
    variant_key     VARCHAR(128) NOT NULL COMMENT 'stable key within a product, default for the base SKU',
    name            VARCHAR(128) NOT NULL DEFAULT '' COMMENT 'option label, e.g. 曜金黑 / 256GB',
    spec            VARCHAR(255) NOT NULL DEFAULT '',
    attributes_json VARCHAR(2048) NOT NULL DEFAULT '{}',
    sort_order      INT          NOT NULL DEFAULT 0,
    created_at      TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (sku_id),
    UNIQUE KEY uk_product_sku_variant (product_id, variant_key),
    KEY idx_product_sku_product (product_id, sort_order, sku_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

INSERT INTO product_sku (sku_id, product_id, variant_key, name, spec, attributes_json, sort_order)
SELECT id, id, 'default', '默认规格', spec, '{}', 0 FROM product;
