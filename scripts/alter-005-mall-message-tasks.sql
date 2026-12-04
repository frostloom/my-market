-- Caller-selected schema only. New task timestamps are UTC Unix milliseconds,
-- not driver-loc-dependent DATETIME values. No change to legacy timestamps.
CREATE TABLE IF NOT EXISTS `mall_message_outbox` (
  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `event_id` VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `topic` VARCHAR(127) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `event_type` VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `schema_version` INT UNSIGNED NOT NULL,
  `aggregate_id` VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `aggregate_version` BIGINT UNSIGNED NOT NULL,
  `occurred_at_ms` BIGINT NOT NULL,
  `payload_raw` LONGBLOB NOT NULL COMMENT 'Authoritative exact JSON bytes; no fallback',
  `payload` JSON NOT NULL COMMENT 'Queryable projection only',
  `deliver_at` BIGINT NOT NULL DEFAULT 0 COMMENT 'UTC Unix ms; 0 NORMAL only',
  `next_run_at` BIGINT NOT NULL COMMENT 'UTC Unix ms',
  `status` TINYINT NOT NULL DEFAULT 1 COMMENT '1 pending 2 delivered 3 failed',
  `attempt_count` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  `lease_owner` VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  `lease_until` BIGINT NOT NULL DEFAULT 0 COMMENT 'UTC Unix ms',
  `generation` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  `last_error` VARCHAR(512) NOT NULL DEFAULT '',
  `created_at` BIGINT NOT NULL COMMENT 'UTC Unix ms',
  `updated_at` BIGINT NOT NULL COMMENT 'UTC Unix ms',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_event_id` (`event_id`),
  KEY `idx_status_next` (`status`,`next_run_at`,`id`),
  KEY `idx_status_delivery` (`status`,`deliver_at`,`id`),
  KEY `idx_lease_generation` (`lease_until`,`generation`)
) ENGINE=InnoDB COMMENT='Ordinary commerce durable messages; acceptance is not task completion';

CREATE TABLE IF NOT EXISTS `mall_deadline_tasks` (
  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `order_no` VARCHAR(21) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `task_type` VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `version` BIGINT UNSIGNED NOT NULL,
  `due_at` BIGINT NOT NULL COMMENT 'UTC Unix ms',
  `next_run_at` BIGINT NOT NULL COMMENT 'UTC Unix ms',
  `status` TINYINT NOT NULL DEFAULT 1 COMMENT '1 pending 2 done 3 failed',
  `attempt_count` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  `lease_owner` VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  `lease_until` BIGINT NOT NULL DEFAULT 0 COMMENT 'UTC Unix ms',
  `generation` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  `last_error` VARCHAR(512) NOT NULL DEFAULT '',
  `created_at` BIGINT NOT NULL COMMENT 'UTC Unix ms',
  `updated_at` BIGINT NOT NULL COMMENT 'UTC Unix ms',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_order_type_version` (`order_no`,`task_type`,`version`),
  KEY `idx_status_due` (`status`,`due_at`,`next_run_at`,`id`),
  KEY `idx_lease_generation` (`lease_until`,`generation`)
) ENGINE=InnoDB COMMENT='Ordinary commerce deadline receipts; business handlers must be idempotent';

CREATE TABLE IF NOT EXISTS `mall_failed_messages` (
  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `source` VARCHAR(127) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `message_id` VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `body` LONGBLOB NOT NULL COMMENT 'Original bytes, including invalid JSON',
  `status` TINYINT NOT NULL DEFAULT 1 COMMENT '1 pending 2 done 3 failed',
  `generation` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  `last_error` VARCHAR(512) NOT NULL DEFAULT '',
  `created_at` BIGINT NOT NULL COMMENT 'UTC Unix ms',
  `updated_at` BIGINT NOT NULL COMMENT 'UTC Unix ms',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_source_message` (`source`,`message_id`),
  KEY `idx_status_id` (`status`,`id`)
) ENGINE=InnoDB COMMENT='Durable failed inbox; requeue API belongs to Task4';

CREATE TABLE IF NOT EXISTS `mall_task_audits` (
  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `source` VARCHAR(127) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `message_id` VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `from_generation` BIGINT UNSIGNED NOT NULL,
  `to_generation` BIGINT UNSIGNED NOT NULL,
  `operator` VARCHAR(128) NOT NULL,
  `reason` VARCHAR(512) NOT NULL,
  `error` VARCHAR(512) NOT NULL DEFAULT '',
  `created_at` BIGINT NOT NULL COMMENT 'UTC Unix ms',
  PRIMARY KEY (`id`),
  KEY `idx_source_message` (`source`,`message_id`,`id`)
) ENGINE=InnoDB COMMENT='Append-only task audit history; no requeue API in Task2';
