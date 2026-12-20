-- 共享信封把主体与关联信息放在嵌套的 context 对象里，而查询侧按顶层列读取。
-- Kafka Connect 的 JsonConverter 会把 context 原样作为对象发送；连接器用
-- input_format_json_read_objects_as_strings=1 将它写进 context 字符串列，
-- 再由各列 DEFAULT 表达式展开为 subject_id/workspace_id/session_id 等列。
-- 显式传入顶层列的历史写入与测试数据继续以显式值为准。
ALTER TABLE analytics.raw_behavior
    ADD COLUMN IF NOT EXISTS context String DEFAULT '';

ALTER TABLE analytics.raw_behavior
    MODIFY COLUMN subject_id Nullable(String) DEFAULT nullIf(JSONExtractString(context, 'subject_id'), ''),
    MODIFY COLUMN workspace_id Nullable(String) DEFAULT nullIf(JSONExtractString(context, 'workspace_id'), ''),
    MODIFY COLUMN session_id Nullable(String) DEFAULT nullIf(JSONExtractString(context, 'session_id'), ''),
    MODIFY COLUMN traceparent Nullable(String) DEFAULT nullIf(JSONExtractString(context, 'traceparent'), ''),
    MODIFY COLUMN request_id Nullable(String) DEFAULT nullIf(JSONExtractString(context, 'request_id'), '');

ALTER TABLE analytics.raw_fact
    ADD COLUMN IF NOT EXISTS context String DEFAULT '';

ALTER TABLE analytics.raw_fact
    MODIFY COLUMN subject_id Nullable(String) DEFAULT nullIf(JSONExtractString(context, 'subject_id'), ''),
    MODIFY COLUMN workspace_id Nullable(String) DEFAULT nullIf(JSONExtractString(context, 'workspace_id'), ''),
    MODIFY COLUMN session_id Nullable(String) DEFAULT nullIf(JSONExtractString(context, 'session_id'), ''),
    MODIFY COLUMN traceparent Nullable(String) DEFAULT nullIf(JSONExtractString(context, 'traceparent'), ''),
    MODIFY COLUMN request_id Nullable(String) DEFAULT nullIf(JSONExtractString(context, 'request_id'), '');
