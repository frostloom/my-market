-- Product detail media and attributes, frozen when the draft is written.
--
-- These are presentation facts of the published offer, not stock or price.
-- Keeping them on the product row means Trade's read-only catalog query reads
-- the same snapshot the merchant submitted; a later description edit needs a
-- new product version through the existing optimistic lock.

ALTER TABLE product
    ADD COLUMN images_json     TEXT NULL COMMENT 'JSON array of image URLs',
    ADD COLUMN attributes_json TEXT NULL COMMENT 'JSON object of key/value attributes';
