-- Product category for buyer category search and operations category views.
--
-- Existing rows default to 精选 so an upgrade keeps every published product
-- visible without a backfill script.

ALTER TABLE product
    ADD COLUMN category VARCHAR(32) NOT NULL DEFAULT '精选' COMMENT 'Product category label';

CREATE INDEX idx_product_category_status ON product (category, status);
