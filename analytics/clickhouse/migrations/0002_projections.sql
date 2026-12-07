-- 增量投影：只保留在重放下仍然正确的那些。
--
-- 这里刻意没有"每日计数"的 SummingMergeTree 投影。原因是真实的：Kafka
-- Connect 的投递语义是 at-least-once（offset 提交与 ClickHouse 写入不是同一个
-- 事务），一次重放会让每个 SummingMergeTree 分片再加一遍计数，而合并永远不会
-- 把它减回去。一个会在重放后静默翻倍的聚合表比没有聚合表更糟。
--
-- 因此：
--   - 计数类聚合由查询 API 在 analytics.raw_fact / analytics.raw_behavior 上
--     用 FINAL 现算（见 analytics/clickhouse/models），重放不改变结果；
--   - 这里只保留按业务主键去重的投影，它的 ReplacingMergeTree 主键就是去重
--     权威，重放只会被主键覆盖，不会累加。
--
-- ClickHouse 24.8 的 refreshable materialized view 仍是实验特性（需要
-- allow_experimental_refreshable_materialized_view），不能作为默认部署依赖，
-- 所以不走那条路。

CREATE DATABASE IF NOT EXISTS analytics;

-- 归因快照：每次点击带着它引用的曝光，用于离线归因重算。
-- 主键是 click_id：同一点击重投只保留最后一条，不会变成两次点击。
-- 这是可重放的离线 join，不是在线服务。
CREATE TABLE IF NOT EXISTS analytics.attribution_clicks
(
    event_date      Date,
    click_id        String,
    exposure_id     Nullable(String),
    subject_id      Nullable(String),
    product_id      Nullable(String),
    occurred_at     String,
    ingested_at     DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(ingested_at)
PARTITION BY toYYYYMM(event_date)
ORDER BY (click_id);

CREATE MATERIALIZED VIEW IF NOT EXISTS analytics.attribution_clicks_mv
TO analytics.attribution_clicks
AS
SELECT
    event_date,
    JSONExtractString(payload, 'click_id')                AS click_id,
    nullIf(JSONExtractString(payload, 'exposure_id'), '') AS exposure_id,
    subject_id,
    nullIf(JSONExtractString(payload, 'product_id'), '')  AS product_id,
    occurred_at
FROM analytics.raw_behavior
WHERE type = 'ProductClicked';
