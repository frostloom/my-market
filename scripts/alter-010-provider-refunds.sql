-- Caller must verify the complete old eighteen-table layout before any DDL.
-- No USE/database creation: caller supplies the owned schema. Additive only:
-- two CREATEs. This file is not atomic across its two statements; a crash
-- mid-way leaves a partial layout that schema-apply refuses to repair
-- implicitly (old 0 tables or the complete 2 tables only).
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
