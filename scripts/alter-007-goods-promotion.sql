-- Caller must verify the complete old fourteen-table layout before any DDL.
-- No schema selection: caller supplies the owned schema.
ALTER TABLE goods
 ADD COLUMN sale_mode TINYINT NOT NULL DEFAULT 0,
 ADD COLUMN sale_mode_version BIGINT UNSIGNED NOT NULL DEFAULT 0,
 ADD COLUMN active_promotion_id BIGINT UNSIGNED NOT NULL DEFAULT 0;
ALTER TABLE seckill_activities
 ADD COLUMN policy_version INT UNSIGNED NOT NULL DEFAULT 0,
 ADD COLUMN promotion_version BIGINT UNSIGNED NOT NULL DEFAULT 0,
 ADD COLUMN ordinary_price_cent BIGINT NOT NULL DEFAULT 0,
 ADD COLUMN effective_deadline_ms BIGINT NOT NULL DEFAULT 0,
 ADD COLUMN stop_at_ms BIGINT NOT NULL DEFAULT 0,
 ADD COLUMN promotion_state TINYINT NOT NULL DEFAULT 0,
 ADD COLUMN allocation_id BIGINT UNSIGNED NOT NULL DEFAULT 0,
 ADD COLUMN allocation_source VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'legacy_independent';

CREATE TABLE mall_inventory_allocations (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
 activity_id BIGINT UNSIGNED NOT NULL,
 goods_id BIGINT UNSIGNED NOT NULL,
 source VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 total BIGINT UNSIGNED NOT NULL,
 reserved BIGINT UNSIGNED NOT NULL DEFAULT 0,
 sold BIGINT UNSIGNED NOT NULL DEFAULT 0,
 returned BIGINT UNSIGNED NOT NULL DEFAULT 0,
 version BIGINT UNSIGNED NOT NULL DEFAULT 1,
 created_at_ms BIGINT NOT NULL,
 updated_at_ms BIGINT NOT NULL,
 PRIMARY KEY (id),
 UNIQUE KEY uk_activity (activity_id),
 KEY idx_goods (goods_id,id),
 CONSTRAINT chk_allocation_counts CHECK (total BETWEEN 1 AND 1000000 AND reserved <= total AND sold <= total-reserved AND returned <= total-reserved-sold),
 CONSTRAINT chk_allocation_source CHECK (source IN ('finite_goods','unlimited','legacy_independent'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE mall_inventory_returns (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
 allocation_id BIGINT UNSIGNED NOT NULL,
 return_key VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 kind TINYINT NOT NULL,
 quantity BIGINT UNSIGNED NOT NULL,
 destination VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 version BIGINT UNSIGNED NOT NULL,
 created_at_ms BIGINT NOT NULL,
 PRIMARY KEY (id),
 UNIQUE KEY uk_allocation_return (allocation_id,return_key,kind),
 KEY idx_allocation (allocation_id,id),
 CONSTRAINT chk_return_quantity CHECK (quantity BETWEEN 1 AND 1000000),
 CONSTRAINT chk_return_kind CHECK (kind IN (1,2)),
 CONSTRAINT chk_return_destination CHECK (destination IN ('ordinary_goods','activity_pool','unlimited','legacy_pool'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
