-- Caller must verify the complete old twenty-one-table layout before any DDL.
-- No USE/database creation: caller supplies the owned schema. Additive and
-- atomic: one CREATE. A crash cannot leave a partial table; a hand-made
-- partial/incompatible layout is refused by schema-apply before any DDL.
CREATE TABLE mall_legacy_cutovers (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
 activity_id BIGINT UNSIGNED NOT NULL,
 goods_id BIGINT UNSIGNED NOT NULL,
 original_price_cent BIGINT NOT NULL,
 ordinary_price_cent BIGINT NOT NULL DEFAULT 0,
 start_at_ms BIGINT NOT NULL,
 end_at_ms BIGINT NOT NULL,
 effective_deadline_ms BIGINT NOT NULL,
 phase TINYINT NOT NULL DEFAULT 1,
 confirmed TINYINT NOT NULL DEFAULT 0,
 migration_after_order_id BIGINT UNSIGNED NOT NULL DEFAULT 0,
 operator VARCHAR(128) NOT NULL,
 reason VARCHAR(512) NOT NULL,
 kafka_topic VARCHAR(127) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 kafka_group VARCHAR(120) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 kafka_boundary_raw LONGBLOB NOT NULL,
 kafka_boundary_json JSON NOT NULL,
 created_at_ms BIGINT NOT NULL,
 updated_at_ms BIGINT NOT NULL,
 PRIMARY KEY (id),
 UNIQUE KEY uk_activity (activity_id),
 KEY idx_phase_id (phase,id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Legacy seckill cutover freeze + Kafka drain proof (Task9b2a)';
