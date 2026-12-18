-- Freeze the buyer's chosen shipping address at confirm time, mirroring the
-- order's other snapshots. The address book stays in Commerce Core; Trade only
-- read it when the preview was built and copies the chosen values here so a
-- later edit or deletion cannot rewrite where an order was shipped.
ALTER TABLE checkout
    ADD COLUMN shipping_address_id BIGINT NULL,
    ADD COLUMN shipping_recipient VARCHAR(64) NULL,
    ADD COLUMN shipping_phone VARCHAR(32) NULL,
    ADD COLUMN shipping_province VARCHAR(64) NULL,
    ADD COLUMN shipping_city VARCHAR(64) NULL,
    ADD COLUMN shipping_district VARCHAR(64) NULL,
    ADD COLUMN shipping_detail VARCHAR(255) NULL,
    ADD COLUMN shipping_label VARCHAR(32) NULL;
