-- my-market market 库 DDL（spec/db-schema.sql）
-- 依据 PRD v0.5 §7 + D15/D17；本 DDL 为字段/索引/枚举的权威定义（PRD §7 草案有已知漂移，以本文件为准）。金额单位：分（BIGINT）。
-- 与 ai 库（ai-gateway 既有）同实例不同 schema：dev 同容器 MySQL :3307。
-- 字符集 utf8mb4 / 引擎 InnoDB / 行格式 DYNAMIC；主键统一 BIGINT UNSIGNED AUTO_INCREMENT。

CREATE DATABASE IF NOT EXISTS `market`
  DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
USE `market`;

-- ---------- 品类 ----------
CREATE TABLE `categories` (
  `id`         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `name`       VARCHAR(32)  NOT NULL COMMENT '精选/手机/服饰/穿搭/家居/福利',
  `sort`       INT          NOT NULL DEFAULT 0,
  `status`     TINYINT      NOT NULL DEFAULT 1 COMMENT '1 上架 0 下架',
  `created_at` DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at` DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_name` (`name`)
) ENGINE=InnoDB COMMENT='商品品类';

-- ---------- 商品 ----------
CREATE TABLE `goods` (
  `id`              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `type`            TINYINT      NOT NULL COMMENT '1 general 2 recharge 3 subscription',
  `category_id`     BIGINT UNSIGNED NOT NULL,
  `name`            VARCHAR(128) NOT NULL,
  `subtitle`        VARCHAR(255) NOT NULL DEFAULT '',
  `price_cent`      BIGINT       NOT NULL COMMENT '售价（分）',
  `orig_price_cent` BIGINT       NOT NULL DEFAULT 0 COMMENT '划线价',
  `face_value_cent` BIGINT       NOT NULL DEFAULT 0 COMMENT 'recharge 面值（分），仅 type=2 有效',
  `bonus_cent`      BIGINT       NOT NULL DEFAULT 0 COMMENT 'recharge 赠送（分），入账=面值+赠送',
  `image_url`       VARCHAR(512) NOT NULL DEFAULT '',
  `detail`          MEDIUMTEXT   NULL COMMENT '详情富文本',
  `stock`           INT          NOT NULL DEFAULT 0 COMMENT 'general 库存；下单事务内条件更新',
  `limited`         TINYINT      NOT NULL DEFAULT 0 COMMENT 'recharge/subscription 是否限量（限量走 stock）',
  `ref_plan_id`     BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT 'subscription 映射 billing plan id',
  `on_sale`         TINYINT      NOT NULL DEFAULT 1,
  `created_at`      DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at`      DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  `sale_mode` TINYINT NOT NULL DEFAULT 0 COMMENT '0 ordinary 1 preparing 2 promotion',
  `sale_mode_version` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  `active_promotion_id` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  PRIMARY KEY (`id`),
  KEY `idx_category` (`category_id`, `id`),
  KEY `idx_type_sale` (`type`, `on_sale`),
  KEY `idx_on_sale_created` (`on_sale`, `created_at`, `id`) COMMENT '在售键集分页 ORDER BY 下推'
) ENGINE=InnoDB COMMENT='商品（general/recharge/subscription）';

-- ---------- 购物车 ----------
CREATE TABLE `cart_items` (
  `id`         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `tenant_id`  BIGINT UNSIGNED NOT NULL,
  `goods_id`   BIGINT UNSIGNED NOT NULL,
  `qty`        INT          NOT NULL DEFAULT 1 COMMENT '1-99',
  `created_at` DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at` DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_tenant_goods` (`tenant_id`, `goods_id`),
  KEY `idx_tenant` (`tenant_id`),
  CONSTRAINT `chk_qty` CHECK (`qty` BETWEEN 1 AND 99)
) ENGINE=InnoDB COMMENT='购物车（可购类型：general/subscription）';

-- ---------- 订单 ----------
CREATE TABLE `mall_orders` (
  `id`             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `order_no`       CHAR(21)     NOT NULL COMMENT 'M+yyyyMMddHHmmss+6位随机',
  `tenant_id`      BIGINT UNSIGNED NOT NULL,
  `status`         TINYINT      NOT NULL COMMENT '1 created 2 paid 3 fulfilled 4 refunded 5 closed',
  `amount_cent`    BIGINT       NOT NULL,
  `idem_key`       VARCHAR(64)  NOT NULL,
  `kind`           TINYINT      NOT NULL COMMENT '1 recharge直购 2 cart混合 3 seckill',
  `closed_reason`  TINYINT      NOT NULL DEFAULT 0 COMMENT '1 timeout 2 user（退款终态为 refunded，流水另记）',
  `paid_at`        DATETIME(3)  NULL,
  `fulfilled_at`   DATETIME(3)  NULL,
  `closed_at`      DATETIME(3)  NULL,
  `created_at`     DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at`     DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  `current_quote_version` BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT 'managed 当前报价版本；legacy 恒 0',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_order_no` (`order_no`),
  UNIQUE KEY `uk_tenant_idem` (`tenant_id`, `idem_key`),
  KEY `idx_tenant_list` (`tenant_id`, `id`),
  KEY `idx_status_created` (`status`, `created_at`) COMMENT '超时扫描/对账'
) ENGINE=InnoDB COMMENT='商城订单主表';

-- ---------- 订单行 ----------
CREATE TABLE `mall_order_items` (
  `id`                  BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `order_id`            BIGINT UNSIGNED NOT NULL,
  `order_no`            CHAR(21)     NOT NULL COMMENT '冗余，履约 ref 用',
  `line_no`             INT          NOT NULL COMMENT '行号从 1；ref_id = order_no:line_no',
  `type`                TINYINT      NOT NULL COMMENT '1 ship(general) 2 credit(recharge) 3 subscribe',
  `goods_id`            BIGINT UNSIGNED NOT NULL,
  `qty`                 INT          NOT NULL,
  `price_snapshot_cent` BIGINT       NOT NULL COMMENT '下单时行价格快照',
  `face_value_cent`     BIGINT       NOT NULL DEFAULT 0,
  `bonus_cent`          BIGINT       NOT NULL DEFAULT 0,
  `ref_plan_id`         BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '订阅行下单时快照 billing plan id（general/recharge 行=0）',
  `created_at`          DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_order_line` (`order_id`, `line_no`),
  KEY `idx_order_no` (`order_no`)
) ENGINE=InnoDB COMMENT='订单行（行级价格快照与履约类型）';

-- ---------- 支付流水 ----------
CREATE TABLE `payment_records` (
  `id`                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `order_no`          CHAR(21)     NOT NULL,
  `provider`          VARCHAR(16)  NOT NULL COMMENT 'mock | stripe_test | wechat',
  `provider_trade_no` VARCHAR(128) NOT NULL DEFAULT '' COMMENT '外部支付单号',
  `status`            TINYINT      NOT NULL COMMENT '1 created 2 paid 3 failed 4 refunded 5 invalidated(改价失效，非退款) 6 refund_pending(渠道补偿待执行，未实际退款)',
  `amount_cent`       BIGINT       NOT NULL,
  `callback_payload`  JSON         NULL COMMENT '回调原文（审计）',
  `signature_verified` TINYINT     NOT NULL DEFAULT 0,
  `created_at`        DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at`        DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  `quote_version`     BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '绑定的报价版本；legacy 恒 0',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_order_provider_trade` (`order_no`,`provider`,`provider_trade_no`),
  KEY `idx_provider_trade` (`provider_trade_no`)
) ENGINE=InnoDB COMMENT='支付流水（Provider 回调幂等依据：uk_order_provider_trade 组合唯一，DB 兜底防重复流水；order_no 前缀覆盖按单查询）';

-- ---------- 履约 outbox ----------
CREATE TABLE `fulfillment_tasks` (
  `id`          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `order_no`    CHAR(21)     NOT NULL,
  `line_no`     INT          NOT NULL,
  `task_type`   TINYINT      NOT NULL COMMENT '1 ship 2 credit 3 subscribe',
  `status`      TINYINT      NOT NULL DEFAULT 1 COMMENT '1 pending 2 done 3 failed 4 voided(退款作废)',
  `retry_count` INT          NOT NULL DEFAULT 0 COMMENT '指数退避，上限 5',
  `last_error`  VARCHAR(512) NOT NULL DEFAULT '',
  `next_run_at` DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `created_at`  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at`  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`id`),
  `generation` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  `lease_owner` VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  `lease_until` BIGINT NOT NULL DEFAULT 0,
  `effect_state` TINYINT NOT NULL DEFAULT 0 COMMENT '0 unattempted 1 attempted/unknown 2 confirmed',
  `dependency_attempts` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  `execution_payload` LONGBLOB NOT NULL DEFAULT (''),
  UNIQUE KEY `uk_order_line` (`order_no`, `line_no`),
  KEY `idx_lease_generation` (`lease_until`, `generation`),
  KEY `idx_status_next` (`status`, `next_run_at`) COMMENT 'worker 拉取/对账扫描'
) ENGINE=InnoDB COMMENT='履约 outbox：支付事务原子写入，worker 异步执行';

-- ---------- 秒杀活动 ----------
CREATE TABLE `seckill_activities` (
  `id`                 BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `goods_id`           BIGINT UNSIGNED NOT NULL,
  `seckill_price_cent` BIGINT       NOT NULL,
  `total_stock`        INT          NOT NULL,
  `sold_stock`         INT          NOT NULL DEFAULT 0 COMMENT 'DB 侧兜底计数',
  `redis_key`          VARCHAR(128) NOT NULL DEFAULT '' COMMENT '库存预热键',
  `start_at`           DATETIME(3)  NOT NULL,
  `end_at`             DATETIME(3)  NOT NULL,
  `status`             TINYINT      NOT NULL DEFAULT 1 COMMENT '1 草稿 2 上线 3 结束',
  `created_at`         DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `policy_version` INT UNSIGNED NOT NULL DEFAULT 0,
  `promotion_version` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  `ordinary_price_cent` BIGINT NOT NULL DEFAULT 0,
  `effective_deadline_ms` BIGINT NOT NULL DEFAULT 0,
  `stop_at_ms` BIGINT NOT NULL DEFAULT 0,
  `promotion_state` TINYINT NOT NULL DEFAULT 0,
  `allocation_id` BIGINT UNSIGNED NOT NULL DEFAULT 0,
  `allocation_source` VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'legacy_independent',
  PRIMARY KEY (`id`),
  KEY `idx_status_window` (`status`, `start_at`, `end_at`),
  KEY `idx_goods` (`goods_id`)
) ENGINE=InnoDB COMMENT='秒杀活动（库存独立于 goods.stock）';

-- ---------- 秒杀订单 ----------
CREATE TABLE `seckill_orders` (
  `id`          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `voucher_no`  CHAR(21)     NOT NULL COMMENT 'seckill 服务预生成，= order_no',
  `activity_id` BIGINT UNSIGNED NOT NULL,
  `tenant_id`   BIGINT UNSIGNED NOT NULL,
  `status`      TINYINT      NOT NULL DEFAULT 1 COMMENT '1 queued 2 pending_payment 3 paid 4 fulfilled 5 timeout 6 cancelled',
  `created_at`  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at`  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_voucher` (`voucher_no`),
  UNIQUE KEY `uk_activity_tenant` (`activity_id`, `tenant_id`) COMMENT '每人限购 1 的最终防线',
  KEY `idx_status_created` (`status`, `created_at`) COMMENT '超时扫描（15 分钟）与对账'
) ENGINE=InnoDB COMMENT='秒杀订单（Kafka 消费者落库）';

-- ---------- 秒杀专用 outbox ----------
CREATE TABLE `seckill_outbox` (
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
  `generation` BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT 'managed 建单租约代数；legacy 恒 0',
  `lease_owner` VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '' COMMENT 'managed 租约持有者；legacy 空串',
  `lease_until` BIGINT NOT NULL DEFAULT 0 COMMENT 'managed 租约到期 UTC 毫秒；0 表示未持有',
  `dependency_attempts` BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT 'managed 依赖失败计数（不占 legacy 5 次毒消息预算）',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_voucher_kind` (`voucher_no`,`kind`),
  KEY `idx_status_next` (`status`,`next_run_at`),
  KEY `idx_lease_generation` (`lease_until`,`generation`)
) ENGINE=InnoDB COMMENT='秒杀专用 outbox（建单/回补），不复用 fulfillment_tasks';

-- Caller-selected schema only. New task timestamps are UTC Unix milliseconds,
-- not driver-loc-dependent DATETIME values. No change to legacy timestamps.
CREATE TABLE `mall_message_outbox` (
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

CREATE TABLE `mall_deadline_tasks` (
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

CREATE TABLE `mall_failed_messages` (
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

CREATE TABLE `mall_task_audits` (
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

-- ---------- 初始品类数据 ----------
INSERT INTO `categories` (`name`, `sort`) VALUES
  ('精选', 1), ('手机', 2), ('服饰', 3), ('穿搭', 4), ('家居', 5), ('福利', 6);

-- Managed inventory budget ledger (returns executed only in Task5b).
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

-- Immutable accepted snapshot for a managed seckill order. Insert only: an
-- accepted origin is never updated/upserted to hide a conflicting acceptance.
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

-- Append-only quotation history. Every accepted version is a new row; there is
-- no ON UPDATE timestamp and no in-place amount rewrite.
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

-- Durable channel-compensation intent (Task7a). One row per provider trade
-- receipt that must be returned through the original channel; the first
-- accepted evidence is immutable (identity/amount/raw/ref are never rewritten).
-- status: 1 pending 2 provider_confirmed 3 deterministic_failed 4 manual_review.
-- payment_record_id/quote_version are 0 only for an unknown manual-review receipt.
CREATE TABLE mall_provider_refunds (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
 refund_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 order_no VARCHAR(21) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 tenant_id BIGINT UNSIGNED NOT NULL,
 payment_record_id BIGINT UNSIGNED NOT NULL,
 quote_version BIGINT UNSIGNED NOT NULL,
 provider VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 provider_trade_no VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 amount_cent BIGINT NOT NULL,
 reason VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 callback_raw LONGBLOB NOT NULL,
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
 UNIQUE KEY uk_refund_id (refund_id),
 UNIQUE KEY uk_provider_trade (provider,provider_trade_no),
 KEY idx_status_next (status,next_run_at,id),
 KEY idx_lease_generation (lease_until,generation),
 KEY idx_order (order_no,id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Durable channel refund intent (Task7a); not a real-funds proof';

-- Actual mock-adapter execution ledger (Task7a). A row exists only because the
-- adapter Refund call really executed; it is not a coordinator-pretend refund
-- and carries no real payment funds. Same refund_id/trade/amount is idempotent.
CREATE TABLE mall_mock_provider_refunds (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
 refund_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 provider_trade_no VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 amount_cent BIGINT NOT NULL,
 created_at_ms BIGINT NOT NULL,
 PRIMARY KEY (id),
 UNIQUE KEY uk_refund_id (refund_id),
 UNIQUE KEY uk_provider_trade (provider_trade_no)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Mock provider refund execution ledger (no real funds)';

-- Natural promotion deadline receipts (Task9b1). This is a seckill-owned table
-- with its own activity key; it must never be mall_deadline_tasks, whose key is
-- order_no and whose consumer is the order worker. One row per activity/type/
-- promotion version; due_at is the ORIGINAL accepted end instant and is never
-- moved by a manual stop or by recovery. status: 1 pending 2 done 3 failed.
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

-- Legacy cutover record (Task9b2a). One immutable-ish row per frozen legacy
-- activity: it preserves the original price/window/source and the first frozen
-- effective deadline D, and it stores the exact per-partition Kafka drain proof
-- only after the gate is closed, Redis pending is zero and every related create/
-- restock/compensation outbox row is done. phase: 1 frozen_unconfirmed,
-- 2 migrating, 3 normalized_ready. ordinary_price_cent stays 0/unconfirmed until
-- Task9b2 explicitly confirms it; kafka_boundary_raw is the authoritative LONGBLOB
-- (kafka_boundary_json is only a query projection). An empty raw boundary ("[]")
-- is a frozen-but-unproven sentinel, never a drained proof.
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
