-- Caller must verify the complete old eighteen-table layout before any DDL.
-- No USE/database creation: caller supplies the owned schema. Additive and
-- atomic: one ALTER adds the four managed create-lease columns and its index.
-- A crash cannot leave a partially added fence because the statement is atomic;
-- a hand-made partial layout is refused by schema-apply before any DDL.
ALTER TABLE seckill_outbox
 ADD COLUMN generation BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT 'managed 建单租约代数；legacy 恒 0',
 ADD COLUMN lease_owner VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '' COMMENT 'managed 租约持有者；legacy 空串',
 ADD COLUMN lease_until BIGINT NOT NULL DEFAULT 0 COMMENT 'managed 租约到期 UTC 毫秒；0 表示未持有',
 ADD COLUMN dependency_attempts BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT 'managed 依赖失败计数（不占 legacy 5 次毒消息预算）',
 ADD KEY idx_lease_generation (lease_until,generation);
