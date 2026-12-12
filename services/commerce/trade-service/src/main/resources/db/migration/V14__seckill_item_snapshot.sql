-- Preserve the seckill item facts Go froze at acceptance.
--
-- The original V6 reservation anchor stored prices but not whether the unit
-- ships or grants AI credit. Without these columns a Java-created order cannot
-- reproduce the accepted fulfilment snapshot.

ALTER TABLE seckill_reservation
    ADD COLUMN face_value_cent BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN bonus_cent BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN item_type TINYINT NOT NULL DEFAULT 1,
    ADD CONSTRAINT chk_seckill_reservation_item CHECK (
        item_type IN (1, 2)
        AND face_value_cent >= 0
        AND bonus_cent >= 0
        AND ((item_type = 1 AND face_value_cent = 0 AND bonus_cent = 0)
             OR item_type = 2)
    );
