-- Caller must verify the complete old sixteen-table layout before any DDL.
-- No USE/database creation: caller supplies the owned schema. Additive only:
-- two ALTERs (one column each) and two CREATEs. This file is not atomic across
-- its four statements; a crash mid-way leaves a partial layout that schema-apply
-- refuses to repair implicitly.
ALTER TABLE mall_orders
 ADD COLUMN current_quote_version BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT 'managed 当前报价版本；legacy 恒 0';
ALTER TABLE payment_records
 ADD COLUMN quote_version BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '绑定的报价版本；legacy 恒 0';

CREATE TABLE mall_order_origins (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
 order_no VARCHAR(21) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 event_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 tenant_id BIGINT UNSIGNED NOT NULL,
 activity_id BIGINT UNSIGNED NOT NULL,
 allocation_id BIGINT UNSIGNED NOT NULL,
 goods_id BIGINT UNSIGNED NOT NULL,
 promotion_version BIGINT UNSIGNED NOT NULL,
 policy_version INT UNSIGNED NOT NULL,
 accepted_at_ms BIGINT NOT NULL,
 start_at_ms BIGINT NOT NULL,
 end_at_ms BIGINT NOT NULL,
 ordinary_price_cent BIGINT NOT NULL,
 seckill_price_cent BIGINT NOT NULL,
 face_value_cent BIGINT NOT NULL,
 bonus_cent BIGINT NOT NULL,
 item_type TINYINT NOT NULL,
 created_at_ms BIGINT NOT NULL,
 PRIMARY KEY (id),
 UNIQUE KEY uk_order_no (order_no),
 UNIQUE KEY uk_event_id (event_id),
 KEY idx_activity (activity_id,id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Managed order immutable accepted origin';

CREATE TABLE mall_order_quotes (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
 order_no VARCHAR(21) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 quote_version BIGINT UNSIGNED NOT NULL,
 price_phase VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 amount_cent BIGINT NOT NULL,
 discount_deadline_ms BIGINT NOT NULL,
 payment_deadline_ms BIGINT NOT NULL,
 repriced_at_ms BIGINT NOT NULL,
 created_at_ms BIGINT NOT NULL,
 PRIMARY KEY (id),
 UNIQUE KEY uk_order_version (order_no,quote_version),
 KEY idx_payment_deadline (payment_deadline_ms,id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Managed order append-only quotation history';
