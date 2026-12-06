-- Catalog and pricing.
--
-- Catalog owns what a product is and whether it may be sold; it owns no
-- sellable stock. Trade asks for a published offer snapshot and reserves
-- inventory itself, so a catalog change cannot move stock and a stock change
-- cannot alter a price.
--
-- An AI product references a Billing plan. The reference is a string, not a
-- foreign key: the Billing schema is a separate authority and this schema must
-- never join across to it.

CREATE TABLE product (
    id                   BIGINT       NOT NULL AUTO_INCREMENT,
    shop_id              BIGINT       NOT NULL,
    name                 VARCHAR(128) NOT NULL,
    spec                 VARCHAR(255) NOT NULL DEFAULT '',
    ai_product           TINYINT(1)   NOT NULL DEFAULT 0,
    entitlement_plan_ref VARCHAR(128) NULL,
    status               VARCHAR(20)  NOT NULL COMMENT 'DRAFT / PENDING_REVIEW / PUBLISHED / DELISTED',
    version              BIGINT       NOT NULL DEFAULT 1,
    created_at           TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at           TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_product_shop_status (shop_id, status),
    -- An AI product without a plan would be a promise to deliver an entitlement
    -- no plan can fulfil. The constraint states that at the storage layer too,
    -- so a direct insert cannot bypass the application rule.
    CONSTRAINT chk_ai_product_has_plan
        CHECK (ai_product = 0 OR (entitlement_plan_ref IS NOT NULL AND entitlement_plan_ref <> ''))
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- A price is a versioned row, never an in-place overwrite: publishing appends,
-- and the publisher must name the version they read. That is what makes two
-- concurrent price edits a detected conflict rather than a silent last-writer.
CREATE TABLE sku_price (
    sku_id     BIGINT    NOT NULL,
    version    BIGINT    NOT NULL,
    price_cents BIGINT   NOT NULL COMMENT 'fen; RMB only in the first release',
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (sku_id, version)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
