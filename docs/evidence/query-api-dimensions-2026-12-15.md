# Query API 维度分组查询：2026-12-15

`services/analytics/query-api` 的 `dimensions` 参数此前返回 `501`；本次为目录
中全部 14 个指标实现按声明维度的分组投影。

## 改动

- `Result` 增加 `Groups []Group`：每个 `Group` 包含维度值映射 `dimensions`
  与可空 `value`；分组查询的顶层 `value` 为 `null`，`dimensions` 回显请求
  维度名。重复维度去重后保持请求顺序。
- `groupedQueries` 为每个指标定义独立 SQL 构建器，复用标量的分子/分母语义，
  维度从该指标的左表（cohort）投影，缺失维度值统一进入 `"unknown"` 桶。
- 结账/履约类指标在请求 `product_id` 维度时按事件中的不可变行快照
  （`lines[]` / `delivered_lines[]`）拆分；其他维度直接读取事件快照字段。
- SQL 仍只由目录与校验后的维度名生成；请求文本不进入语句。
- HTTP 处理器对有效维度请求返回 `200` 与 `groups`；仅当未来指标缺少分组
  投影时保留 `501` fail-closed。

## 验证

```text
go test ./services/analytics/query-api -count=1
ok github.com/frostloom/my-market/services/analytics/query-api
```

测试覆盖：分组结果解析与 nullable 值、每个目录指标的每个声明维度都能生成
`GROUP BY` 语句、HTTP `dimensions=shop_id` 返回 `groups`。

## 边界

- 未启动真实 ClickHouse；SQL 语法通过生成结果合同测试校验，真实数据对账仍
  需携带 `CLICKHOUSE_URL/CLICKHOUSE_USER` 运行 `golden_test.go`。
- `product_id` 维度按行拆分，跨商品的 checkout/fulfillment 会进入多个桶，
  分组结果按维度桶解读时不可相加。
