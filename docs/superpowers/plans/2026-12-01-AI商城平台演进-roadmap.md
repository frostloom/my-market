# AI 商城平台演进 Implementation Roadmap

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在保留 Go AI 与 R4 Go 秒杀资产的前提下，用 Java 建设普通商城和交易核心，并分阶段接入 Keycloak、Kafka/ClickHouse、统一 AI 客服、前端与 K8s。

**Architecture:** 本路线图是计划套件的索引和跨阶段门禁，不直接替代各子计划。项目尚未上线，开发数据允许重建；R4 合并前只执行文档与验收准备，R4 合并后重新冻结实际 Schema/Proto/Topic，再依次执行后续计划。

**Tech Stack:** Go（版本取 R4 Freeze Manifest）、Java 21、Spring Boot/MyBatis/Flyway/Keycloak/Kafka/RocketMQ/ClickHouse（精确版本在 R4 后物化计划锁定）、MySQL、Redis、Langfuse、Vue 3、pnpm、Kustomize、Testcontainers、k6/ghz。

**Spec:** `docs/superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md`

## Global Constraints

- Go AI Gateway/Router/Agent/Billing 与 R4 Go 秒杀保留，不因 Java 引入而重写。
- Java 首版只有 `commerce-edge`、`commerce-core`、`trade-service` 三个部署单元。
- Keycloak 提供 OIDC/OAuth2、登录、MFA、Token、Session 和 JWKS；不自研授权服务器。
- `subject_id` 表示 Keycloak 主体；`workspace_id` 仅表示 AI API Key、余额、套餐和账单隔离单位。
- Java Trade 是普通库存、结算、订单、支付、履约、售后和退款权威；Go Seckill 只管理明确划拨的活动库存。
- RocketMQ 只承载商城任务/命令/截止唤醒；Kafka 只承载不可变事实、行为和 AI/Billing 事件；禁止同一商城任务跨 MQ 双发或自动回退。
- MySQL 是可变业务状态事实源；Redis 不作为永久余额、库存、订单或优惠券账本。
- 复用现有 `pkg/observability`、`pkg/metrics`、`pkg/kafka`、Billing Outbox、`deploy/langfuse`、`eval/ai-gateway` 和现有 Vue 前端，不建设第二套。
- 系统未上线；允许重建开发数据，不实施生产 Cohort 灰度、零停机双写或长期双格式兼容。
- 首版不实现平台佣金、商家应收、提现、真实分账、多币种、税费引擎和完整拒付自动化。
- 每项实现必须 RED → GREEN → REFACTOR；单元/组件测试与源码共置，顶层 `tests/` 只放跨服务系统测试。
- 当前设计阶段禁止修改产品代码、安装依赖、提交、推送或合并；执行阶段每次提交均须得到当时授权。

## Review Focus

1. **消息结果不明确**：Producer 超时、ACK 丢失或 Consumer 重投时，稳定业务 ID 不得产生重复订单、库存、权益或退款。
2. **身份伪造**：请求体中的 `workspace_id`、`buyer_subject_id`、`merchant_id`、`shop_id` 必须被忽略或拒绝，权威 ID 从认证上下文和领域关系解析。
3. **库存守恒**：普通库存、活动划拨、秒杀预留、订单占用、已售和归还必须可对账，不得双卖或双归还。
4. **价格/优惠快照**：支付、履约和退款必须使用下单时不可变分摊快照，不能用当前商品价或活动规则重算。
5. **观测降级**：Kafka、ClickHouse、Langfuse、Prometheus Exporter 故障不得阻塞模型响应、支付、履约或退款。

---

## Plan Suite

> 每份计划都有「模板骨架」与 `.materialized.md`（已绑定真实路径、测试类/方法、Run 命令与 ledger）两个文件。**执行一律用 `.materialized.md`**；模板只保留约束与 Review Focus，顶部有指针。

| 顺序 | 子计划 | 进入条件 | 退出门禁 |
|---|---|---|---|
| 0 | `2026-12-01-R4前设计与验收准备.md` | 设计已批准、R4 尚未合并 | R4 合并验收清单、资产矩阵、目标契约草案、指标目录完成 |
| 1 | `2026-12-01-R4冻结与Go-Java评测.md` | R4 已合并 main | 冻结 SHA/Schema/Proto/MQ，完成公平小规模评测与报告 |
| 2 | [`2026-12-01-身份契约与Java工程基础.materialized.md`](2026-12-01-身份契约与Java工程基础.materialized.md) | Plan 1 通过 | Keycloak、身份上下文、W3C Trace、Proto/Gradle/pnpm 基础通过 |
| 3 | [`2026-12-01-Java商城与交易核心.materialized.md`](2026-12-01-Java商城与交易核心.materialized.md) | Plan 2 通过 | 三 Java 部署单元、新业务、库存/交易/售后与 Go 秒杀契约通过 |
| 4 | [`2026-12-01-事件分析AI客服前端与K8s.materialized.md`](2026-12-01-事件分析AI客服前端与K8s.materialized.md) | Plan 3 通过 | Kafka/CH、AI 工具、现有 Langfuse 扩展、完整前端、K8s 验收通过 |

## Cross-plan Interfaces

### Identity Context

`PrincipalContext` 的字段、可选性、消息分层与信任边界以 `docs/contracts/principal-context.proto.txt`（[草案](../../contracts/principal-context.proto.txt)）为唯一权威；本路线图不复制字段清单。领域 ID 不从通用 Principal 任意传入；ShopMember、订单归属等由领域服务查询。

### Inventory and Seckill IDs

```text
allocation_id  # Java Trade 将库存划拨给 Go Seckill 的稳定 ID
reservation_id # Go Seckill 原子预留的稳定 ID
```

Java Trade 以 `reservation_id` 唯一约束幂等创建最终订单。

### Async Contract Envelope

异步信封（命令/事实/行为/唤醒的必填字段、可选 `context`、稳定业务 ID 与幂等键规则）以 `docs/contracts/async-envelope.schema.json`（[草案](../../contracts/async-envelope.schema.json)）为唯一权威；本路线图不复制信封 JSON。`context` 只携带经分类允许的可选追踪字段；Broker Message ID/Offset 不是业务幂等键。

## Stage Gate Procedure

每个子计划结束均执行：

- [ ] 运行该计划列出的单元、集成、E2E、负载和故障测试。
- [ ] 运行受影响语言的全量构建、静态检查、生成代码漂移检查。
- [ ] 由新的审查者执行规格符合性和代码质量审查。
- [ ] 记录实际版本、命令、退出码、跳过项和未验证边界。
- [ ] 更新 `docs/superpowers/plans/` 中下一计划的基线引用；禁止沿用过期 SHA/Schema 假设。
- [ ] 未达到退出门禁时，不进入下一计划。

## Final Acceptance

- [ ] Go AI、Go Seckill、Java Commerce、Keycloak、Kafka、RocketMQ、Redis、MySQL、ClickHouse 和 Langfuse 的职责与设计一致。
- [ ] Customer Web 和 Operations Web 完成核心 E2E。
- [ ] AI 推荐 → 用户确认 → 加购物车、AI 售后申请、AI 商品履约通过跨语言 E2E。
- [ ] 重复消息、Broker 重启、数据库超时、下游结果不明确和 Pod 重启均有恢复证据。
- [ ] ClickHouse 指标与 MySQL 权威数据对账在允许误差内。
- [ ] K8s Probe、HPA、PDB、NetworkPolicy、Secret、备份恢复和告警完成实测并准确声明单节点/HA 边界。
- [ ] 所有分支审查通过后，才向用户请求提交、推送和合并 `main` 的授权。
