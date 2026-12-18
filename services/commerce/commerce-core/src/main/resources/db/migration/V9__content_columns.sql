-- Storefront homepage and curated columns.
--
-- A column is an ordered set of published products with a lifecycle of
-- DRAFT -> PUBLISHED -> HIDDEN. Version guards keep two operations editors
-- from overwriting each other; product assignments are ordered independently
-- of product ids.

CREATE TABLE content_column (
    id          BIGINT       NOT NULL AUTO_INCREMENT,
    name        VARCHAR(128) NOT NULL,
    slug        VARCHAR(64)  NOT NULL,
    description VARCHAR(255) NOT NULL DEFAULT '',
    position    INT          NOT NULL DEFAULT 0,
    status      VARCHAR(16)  NOT NULL DEFAULT 'DRAFT' COMMENT 'DRAFT / PUBLISHED / HIDDEN',
    version     BIGINT       NOT NULL DEFAULT 1,
    created_at  TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at  TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    UNIQUE KEY uk_content_column_slug (slug)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE content_column_product (
    column_id  BIGINT    NOT NULL,
    product_id BIGINT    NOT NULL,
    position   INT       NOT NULL DEFAULT 0,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (column_id, product_id),
    KEY idx_column_product_order (column_id, position)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
