-- Caller must verify the complete old twenty-table layout before any DDL.
-- No USE/database creation: caller supplies the owned schema. Additive and
-- atomic: one CREATE. A crash cannot leave a partial table; a hand-made
-- partial/incompatible layout is refused by schema-apply before any DDL.
CREATE TABLE mall_promotion_deadlines (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
 activity_id BIGINT UNSIGNED NOT NULL,
 task_type VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 promotion_version BIGINT UNSIGNED NOT NULL,
 due_at BIGINT NOT NULL,
 status TINYINT NOT NULL DEFAULT 1,
 generation BIGINT UNSIGNED NOT NULL DEFAULT 0,
 attempt_count BIGINT UNSIGNED NOT NULL DEFAULT 0,
 lease_owner VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
 lease_until BIGINT NOT NULL DEFAULT 0,
 next_run_at BIGINT NOT NULL,
 last_error VARCHAR(512) NOT NULL DEFAULT '',
 created_at BIGINT NOT NULL,
 updated_at BIGINT NOT NULL,
 PRIMARY KEY (id),
 UNIQUE KEY uk_activity_type_version (activity_id,task_type,promotion_version),
 KEY idx_status_due (status,due_at,next_run_at,id),
 KEY idx_lease_generation (lease_until,generation)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Seckill promotion natural-deadline receipts (Task9b1)';
