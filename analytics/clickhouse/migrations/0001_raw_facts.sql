-- 原始事实表：Kafka Connect Sink 的唯一落点。
--
-- 每张表只存一类事件，按 event_id 去重。Sink 的投递语义是 at-least-once
-- （Kafka Connect 的 offset 提交与 ClickHouse 写入不是同一个事务），所以
-- 去重必须在表里做，而不是假设恰好一次：
--   - ReplacingMergeTree(event_id) 在后台合并时按主键保留最后一条；
--   - 查询侧一律 FINAL（见 analytics/clickhouse/models），保证合并前也不重复；
--   - 同一 event_id 的重复投递携带相同 payload，因此"最后一条"就是唯一一条。
--
-- 分区按事件日期，排序键按 (类型内主键, event_id)。日期分区让迟到事件和
-- 重放可以按天重算，而不必扫描全表。

CREATE DATABASE IF NOT EXISTS analytics;

-- 行为事实：浏览器经 Collector 采集。payload 是白名单字段的 JSON。
CREATE TABLE IF NOT EXISTS analytics.raw_behavior
(
    event_id          String,
    business_id       String,
    idempotency_key   String,
    domain_owner      LowCardinality(String),
    kind              LowCardinality(String),
    type              LowCardinality(String),
    version           LowCardinality(String),
    occurred_at       String,
    event_date        Date DEFAULT toDate(parseDateTimeBestEffort(occurred_at)),
    producer          LowCardinality(String),
    aggregate_id      String,
    aggregate_version String,
    subject_id        Nullable(String),
    workspace_id      Nullable(String),
    session_id        Nullable(String),
    traceparent       Nullable(String),
    request_id        Nullable(String),
    payload           String,
    ingest_received_at DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(ingest_received_at)
PARTITION BY toYYYYMM(event_date)
ORDER BY (type, event_id)
SETTINGS index_granularity = 8192;

-- 业务事实：各服务 Outbox 写入（支付、退款、履约、券、评价等）。
CREATE TABLE IF NOT EXISTS analytics.raw_fact
(
    event_id          String,
    business_id       String,
    idempotency_key   String,
    domain_owner      LowCardinality(String),
    kind              LowCardinality(String),
    type              LowCardinality(String),
    version           LowCardinality(String),
    occurred_at       String,
    event_date        Date DEFAULT toDate(parseDateTimeBestEffort(occurred_at)),
    producer          LowCardinality(String),
    aggregate_id      String,
    aggregate_version String,
    subject_id        Nullable(String),
    workspace_id      Nullable(String),
    session_id        Nullable(String),
    traceparent       Nullable(String),
    request_id        Nullable(String),
    payload           String,
    ingest_received_at DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(ingest_received_at)
PARTITION BY toYYYYMM(event_date)
ORDER BY (type, event_id)
SETTINGS index_granularity = 8192;

-- 隔离区：Sink 拒绝的坏记录（未知 Schema、PII 命中、坏 JSON）。
-- 只存身份与原因，不存被拒载荷原文——被拒的原因常常正是载荷里有 PII。
CREATE TABLE IF NOT EXISTS analytics.quarantine
(
    topic             String,
    partition         Int32,
    kafka_offset      Int64,
    reason            String,
    raw_sha256        String,
    raw_size          UInt32,
    quarantined_at    DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = MergeTree
PARTITION BY toYYYYMM(quarantined_at)
ORDER BY (topic, quarantined_at)
SETTINGS index_granularity = 8192;

-- 事实流里出现的非 JSON 原始行（例如被错误写入的 DLQ 记录）只保留身份，
-- 不保留原文：原文可能正是它被隔离的原因。Sink 的 DLQ 由 Connect 自身持有，
-- 这张表是给离线质量规则用的同一份身份。
CREATE TABLE IF NOT EXISTS analytics.rejected_ingress
(
    topic             String,
    partition         Int32,
    kafka_offset      Int64,
    raw_sha256        String,
    raw_size          UInt32,
    received_at       DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = MergeTree
PARTITION BY toYYYYMM(received_at)
ORDER BY (topic, received_at)
SETTINGS index_granularity = 8192;
