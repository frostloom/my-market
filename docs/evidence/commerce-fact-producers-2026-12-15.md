# Commerce 分析事实生产者：2026-12-15

`commerce.trade.facts.v1`、`commerce.marketing.facts.v1`、
`commerce.review.facts.v1` 此前只有 Kafka 绑定和 ClickHouse Sink 配置，没有
服务写入。本次为已评审事件目录中的事件补齐事务 Outbox 生产者和 Kafka relay。

## 写入的事件

| Topic | 事件 | 写入点（与业务状态同一事务） |
|---|---|---|
| `commerce.trade.facts.v1` | `CheckoutConfirmed` | `CheckoutService.confirm`：结账聚合、`PAYMENT_DUE` 与事实一起提交；每个商户单一条事件，行号按商户单内 1 起编号，`paid_quantity` 为行数量之和，`payment_deadline` 为确认时间 + 15 分钟 |
| `commerce.trade.facts.v1` | `PaymentSucceeded` | `PaymentService.handleCallback`：结算事务内写入；`business_id` 固定为 `checkout_id` 以支持 Query API 对账 join；订单已关闭后的扣款写 `valid_checkout_payment=false` |
| `commerce.trade.facts.v1` | `RefundSucceeded` | `AfterSaleService.executeRefund`：退款预算结算、终态 `SUCCEEDED` 与事实一起提交，`refund_kind=paid-line-merchandise` |
| `commerce.marketing.facts.v1` | `CouponClaimed` | `JdbcCouponStore.insert`：券实例与台账提交事务内；平台级模板暂以 `shop_id="0"` 表示 |
| `commerce.marketing.facts.v1` | `CouponRedeemed` | `JdbcCouponStore.redeem`：核销状态与台账提交事务内，携带模板折扣金额 |
| `commerce.review.facts.v1` | `ReviewSubmitted` | `JdbcReviewStore.insert`：评价行提交事务内，携带商户单、行号、商品和交付资格引用，不含评价正文 |

未产生 `CouponReleased` / `ReviewModerated`：这两个类型出现在预评审
`contracts/bindings/kafka.yaml`，但 `analytics/contracts/event-catalog.yaml`
尚无其最小字段契约；当前离线指标也不依赖它们。

## 存储、授权与投递

- 新表 `analytics_outbox`（`services/commerce/commerce-core/src/main/resources/db/migration/V7__analytics_outbox.sql`）保存完整共享信封 JSON、topic、partition key 和 `PENDING/SENT` 状态；`event_id` 为主键，重试同一逻辑事实时忽略重复插入。
- 信封编码器 `AnalyticsEnvelopeCodec` 只输出 `docs/contracts/async-envelope.schema.json` 的 12 个必填字段和可选 `context.subject_id`，轨迹/请求/会话 ID 不进入事实。
- `commerce-grant.sh` 新增 `WRITE_GRANTS`，给 `trade` 账号 `analytics_outbox` 的 `SELECT/INSERT/UPDATE` 权限；`READ_ONLY_GRANTS` 增加 `shop` 供 `merchant_id` 查询。Compose 与 Kustomize ConfigMap 均已配置 `COMMERCE_ANALYTICS_KAFKA_BROKERS`，NetworkPolicy 放行 Kafka 9092。
- `AnalyticsFactRelay` 仅在配置 broker 时注册；逐行发送，只有 broker 返回确认才标记 `SENT`，超时或异常保持 `PENDING` 并累加 `attempts`，下次以同一 `event_id` 重发。未配置 broker 时事实保留 `PENDING`，下单、支付和退款照常提交。

## 验证

```text
./gradlew :services:commerce:commerce-core:test :services:commerce:edge:test :services:commerce:trade-service:test --offline
go test ./deploy/compose ./deploy/kustomize/base ./analytics/connectors -count=1
```

新增测试：

- `AnalyticsEnvelopeTest`：六类事实的信封字段集合、topic/partition key、payload 锚点与「不含评价正文」。
- `AnalyticsOutboxPersistenceTest`（MySQL）：稳定 `event_id` 去重、事务回滚不留事实；领券/核销在同一事务写 `CouponClaimed`/`CouponRedeemed` 且重放不重复；提交评价写 `ReviewSubmitted` 且正文不离开 MySQL。
- `TradeAnalyticsFactsPersistenceTest`（MySQL）：结账确认写 `CheckoutConfirmed` 并带商户、履约组和行快照；事实写入失败时结账与事实一起回滚；支付成功与关闭后扣款分别写 `valid_checkout_payment=true/false`；退款完成写带 `merchant_order_id`/`lineNo`/`product_id` 的 `RefundSucceeded`；relay 首次发送失败保持 `PENDING` 并累加次数，第二次确认后置 `SENT`。

## 边界

- 未启动真实 Kafka/ClickHouse/Connector 联调：生产代码中的 Kafka 发送由 relay 测试覆盖协议行为，真实 broker 投递与 ClickHouse↔MySQL 对账需在 analytics compose profile 启动后验证。
- `GetCouponClaim()` 的归属来源当前是平台级券模板，模板表没有 `shop_id` 列，因此事实中的 `shop_id` 为 `"0"`；分组报表会落入 `0` 桶。后续模板支持店铺归属时直接传入真实店铺 ID。
- `CheckoutConfirmed` 的 `payment_deadline` 由确认时间加支付窗口 15 分钟生成，因为 `checkout` 表当前不存截止时间；实际支付截止任务仍在首次发起支付时创建。
