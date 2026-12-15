# 优惠券释放与评价审核分析事实：2026-12-15

本次补齐事件目录中 `CouponReleased` 与 `ReviewModerated` 的契约和事务 Outbox
生产者，使优惠券释放与评价状态变更与业务状态在同一事务写入
`analytics_outbox`，由 analytics relay 投递到 Kafka。

## 事件契约

| 事件 | Topic | 稳定去重锚点 | 产生时机与 payload |
|---|---|---|---|
| `CouponReleased` | `commerce.marketing.facts.v1` | `coupon_instance_id`、`checkout_id` | `JdbcCouponStore.release` 条件更新 `LOCKED → AVAILABLE/EXPIRED` 成功时写入 `subject_id`、`actor_key`、`coupon_instance_id`、`checkout_id`、`coupon_template_id`、`shop_id`、`released_status`（实际结果状态） |
| `ReviewModerated` | `commerce.review.facts.v1` | `review_id`、`decision_id` | `JdbcReviewStore.moveStatus` 条件更新成功时写入 `review_id`、`decision_id`、`status`、`version`；覆盖 `PUBLISHED`、`HIDDEN`、`REJECTED`、`REMOVED` |

实现位置：

- `analytics/contracts/event-catalog.yaml` 按契约补充两个事件的最小字段、
  `emission` 与可选字段；`analytics/quality/rules.yaml` 七条规则的
  `source_events` 全部加入两个事件。
- `CommerceFacts` 新增 `couponReleased` 与 `reviewModerated` 构建器：
  - `CouponReleased` 事件 ID 为 `CouponReleased:<instanceId>:<checkoutId>`，幂等键
    `coupon-released:<instanceId>:<checkoutId>`，payload 中的
    `released_status` 区分 `AVAILABLE` 与 `EXPIRED`。
  - `ReviewModerated` 事件 ID 为 `ReviewModerated:<reviewId>:<version>`，幂等键与
    `decision_id` 为 `review:<reviewId>:status:<version>`，聚合版本为更新后的
    review 版本；信封不携带评价正文，也不携带审核人上下文。
- `JdbcCouponStore.release` 在现有事务内先完成状态更新与台账写入，再记录事实；
  重复释放因条件更新匹配 0 行而不产生第二条事实。
- `JdbcReviewStore.moveStatus` 改为事务方法：条件更新成功后在事务内读取新状态
  并记录事实；版本过期或状态不匹配时不写事实；Outbox 写入失败时状态与版本一起
  回滚。
- `JdbcReviewStore.insert` 保持只写 `ReviewSubmitted`，同一事务覆盖提交评价；
  `JdbcCouponStore.insert`/`redeem` 的既有事实写入保持不变。

## 验证

```text
./gradlew --no-daemon :services:commerce:commerce-core:test \
  --tests 'com.frostloom.market.analytics.*'
./gradlew --no-daemon :services:commerce:commerce-core:test \
  --tests 'com.frostloom.market.marketing.*' \
  --tests 'com.frostloom.market.review.*' \
  :services:commerce:trade-service:test \
  --tests 'com.frostloom.market.trade.CouponHttpTest' \
  --tests 'com.frostloom.market.trade.ReviewHttpTest'
make verify-platform-plans
```

结果：Gradle 构建成功；平台计划校验 151 个测试通过并校验 26 份文档。新增断言：

- `AnalyticsEnvelopeTest.couponReleasedAndReviewModeratedMatchTheCatalogPayloads`：
  两个事件的 topic、分区键、事件 ID、幂等键、聚合版本、payload 字段，以及
  `ReviewModerated` 不含评价正文和审核上下文。
- `AnalyticsOutboxPersistenceTest.couponReleaseEmitsCouponReleasedWithResultingStatusAndReplayIsIgnored`：
  真实 MySQL 上释放写入 `AVAILABLE`/`EXPIRED` 事实，重复释放不重复写。
- `AnalyticsOutboxPersistenceTest.reviewModerationEmitsOneFactPerConditionalVersionTransition`：
  发布、隐藏、拒绝、移除四类状态各自写入对应事实，过期版本重放不写第二条。
- `AnalyticsOutboxPersistenceTest.aFailedAnalyticsWriteRollsBackCouponReleaseAndReviewModeration`：
  Outbox 故障时优惠券保持 `LOCKED`、没有释放台账，评价状态与版本保持原值。

## 边界

- 生产者写入通过契约校验、信封单测与真实 MySQL 事务测试验证；本地 Compose 分析栈
  仍运行旧镜像，本轮未重跑真实 Kafka→Connect→ClickHouse 对账，后续联调时用新镜像
  启动分析栈并核对 `CouponReleased`/`ReviewModerated` 行数。
- 平台级优惠券模板暂无 `shop_id`，`CouponReleased` 与既有 `CouponClaimed`/
  `CouponRedeemed` 一致使用 `shop_id="0"`。
