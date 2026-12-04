-- Selected schema only. schema-apply verifies the complete old signature before
-- applying this single atomic ALTER, and verifies the new signature afterwards.
-- No USE, database creation, or partial-column repair is permitted here.
ALTER TABLE `fulfillment_tasks`
  ADD COLUMN `generation` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  ADD COLUMN `lease_owner` VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  ADD COLUMN `lease_until` BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN `effect_state` TINYINT NOT NULL DEFAULT 0 COMMENT '0 unattempted 1 attempted/unknown 2 confirmed',
  ADD COLUMN `dependency_attempts` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  ADD COLUMN `execution_payload` LONGBLOB NOT NULL DEFAULT (''),
  ADD KEY `idx_lease_generation` (`lease_until`, `generation`);
