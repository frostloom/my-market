-- R4 Task 2: additive migration; caller must select the target database.
CREATE TABLE IF NOT EXISTS `seckill_outbox` (
  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `voucher_no` CHAR(21) NOT NULL,
  `kind` TINYINT NOT NULL COMMENT '1 create_order 2 restock 3 conflict_compensate',
  `payload` JSON NOT NULL,
  `status` TINYINT NOT NULL DEFAULT 1 COMMENT '1 pending 2 done 3 failed',
  `retry_count` INT NOT NULL DEFAULT 0,
  `last_error` VARCHAR(512) NOT NULL DEFAULT '',
  `next_run_at` DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `created_at` DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at` DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_voucher_kind` (`voucher_no`,`kind`),
  KEY `idx_status_next` (`status`,`next_run_at`)
) ENGINE=InnoDB COMMENT='秒杀专用 outbox（建单/回补），不复用 fulfillment_tasks';
