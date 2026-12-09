-- 秒杀预占事实表：冻结 R4 topic `seckill.orders` 的落点。
--
-- 为什么不是 raw_fact：`raw_fact` 的列是共享分析信封（event_id、occurred_at、
-- domain_owner……）。`seckill.orders` 的唯一真实生产者是 Go mall-seckill，它写的是
-- 冻结的 `ReservationEventV2`（见 services/mall-seckill/internal/seckill/event.go），
-- 字段是 voucher/activity_id/created_ms，没有 occurred_at，也没有共享信封。
-- 把它路由到 raw_fact，第一条真实记录就让连接器任务永久失败：
--
--   Code: 41 ... Cannot read DateTime ... parseDateTimeBestEffort(occurred_at)
--
-- 冻结文件不能为了配表而改写，所以这张表按冻结 payload 的形状建。日期从
-- created_ms 推导，不从一条它从不发送的字段推导。
--
-- 去重与 raw_fact 同策略：ReplacingMergeTree + 查询侧 FINAL，因为 Sink 的
-- at-least-once 重放是正常路径，而 voucher 是这条事实的业务主键（一次预占
-- 一个凭证）。

CREATE TABLE IF NOT EXISTS analytics.raw_seckill
(
    voucher              String,
    activity_id          UInt64,
    tenant_id            UInt64,
    goods_id             UInt64,
    price_cent           Int64,
    face_cent            Int64 DEFAULT 0,
    bonus_cent           Int64 DEFAULT 0,
    item_type            Int8 DEFAULT 0,
    created_ms           Int64,
    -- 以下为 policy2 管理事件才携带的版本字段；legacy 事件缺省为 0。
    event_id             String DEFAULT '',
    transport_version    UInt32 DEFAULT 0,
    policy_version       UInt32 DEFAULT 0,
    ordinary_price_cent  Int64 DEFAULT 0,
    discount_deadline_ms Int64 DEFAULT 0,
    allocation_id        UInt64 DEFAULT 0,
    promotion_version    UInt64 DEFAULT 0,
    start_at_ms          Int64 DEFAULT 0,
    end_at_ms            Int64 DEFAULT 0,
    event_date           Date DEFAULT toDate(fromUnixTimestamp64Milli(created_ms)),
    ingest_received_at   DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(ingest_received_at)
PARTITION BY toYYYYMM(event_date)
ORDER BY voucher
SETTINGS index_granularity = 8192;

-- 每日秒杀预占：按天与活动计数，business 主键是凭证。
CREATE VIEW IF NOT EXISTS analytics.v_seckill_daily AS
SELECT
    event_date,
    activity_id,
    count()                 AS reservations,
    uniqExact(tenant_id)    AS buyers,
    sum(price_cent)         AS gross_cent
FROM analytics.raw_seckill FINAL
GROUP BY event_date, activity_id;
