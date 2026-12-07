-- 查询 API 读取的视图：计数在 FINAL 上现算，重放不改变结果。
--
-- 这些视图是 Operations Web 与 Query API 的唯一读入口。它们不依赖任何
-- SummingMergeTree 投影：at-least-once 重放会让累加型投影静默翻倍，而
-- ReplacingMergeTree + FINAL 对重放是幂等的。

CREATE DATABASE IF NOT EXISTS analytics;

-- 每日事实：按天、按领域、按类型计数。events 是去重后的行数，
-- business_ids 是去重后的业务锚点数（一笔订单一个）。
CREATE VIEW IF NOT EXISTS analytics.v_fact_daily AS
SELECT
    event_date,
    domain_owner,
    type,
    count()                  AS events,
    uniqExact(business_id)   AS business_ids
FROM analytics.raw_fact FINAL
GROUP BY event_date, domain_owner, type;

-- 每日行为：按天、按类型计数，并单独给出主体数。
CREATE VIEW IF NOT EXISTS analytics.v_behavior_daily AS
SELECT
    event_date,
    type,
    count()               AS events,
    uniqExact(subject_id) AS subjects
FROM analytics.raw_behavior FINAL
GROUP BY event_date, type;

-- 归因点击：每次点击一行，带去重后的曝光引用。
CREATE VIEW IF NOT EXISTS analytics.v_attribution_clicks AS
SELECT click_id, exposure_id, subject_id, product_id, event_date, occurred_at
FROM analytics.attribution_clicks FINAL;
