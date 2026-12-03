# 领域契约与运输 Binding 评审草案

> 状态：pre-R4 仅供评审；非可执行契约、非冻结证据，不生成代码
>
> 权威：[总体设计](../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md) §6、§7、§9、§11；[身份](../specs/identity-workspace-model.md)、[聚合](../specs/commerce-aggregate-model.md)、[状态机](../specs/state-machines.md)、[授权](../specs/authorization-matrix.md)。

## Global Constraints

- 只创建本目录的评审文本并扩展离线验证；不修改产品代码、真实 Proto、数据库 Schema、Compose、CI 或 R4 worktree，不提交。
- 本目录不是顶层真实 `contracts/`。R4 合入并冻结后另建真实契约、分配包名/字段号并原子更新生成代码与调用方；`.proto.txt` 每字段均使用 `FIELD_NUMBER_AFTER_R4_FREEZE`，不得传入 Buf/protoc。
- 异步契约按 DOMAIN OWNER 分类，不按 Broker 分类。业务类型/稳定 ID 不随运输改变；只有两个 Binding 文件填写具体 Topic、Tag、Consumer Group、Retention、Partition Key。文件中的名称和数值全部待冻结绑定，无默认线上绑定。
- MySQL 是在线状态权威；领域库不跨 Schema 写或 Join，服务发现不等于鉴权。Kafka 分析或 Langfuse 不可用不得阻塞支付、退款或履约。

```normative
subject: request-body-identity
polarity: forbid
claim: 请求体身份字段永不作为认证权威；主体来自已验证认证上下文，对象权限来自领域权威关系。

subject: tenant-ownership
polarity: forbid
claim: 旧 tenant_id 仅映射 AI workspace_id，不作为商城买家、商家或店铺所有者。

subject: rocketmq-state-authority
polarity: forbid
claim: RocketMQ 只唤醒；MySQL 当前状态、版本及截止的条件事务决定业务执行。
```

## Draft files

| File | Review purpose | Post-R4 materialization |
|---|---|---|
| [principal-context.proto.txt](principal-context.proto.txt) | 验证 Keycloak Subject、Service Principal、短期代理和 AI Workspace，非客户端认证请求体 | `contracts/proto/common/`、`contracts/proto/ai/` |
| [commerce-boundaries.proto.txt](commerce-boundaries.proto.txt) | Trade/Seckill/Billing 接缝与四类工具确认 | `contracts/proto/commerce/`、`contracts/proto/ai/` |
| [async-envelope.schema.json](async-envelope.schema.json) | 稳定命令/事实/行为/唤醒的共享信封评审结构 | 共享定义被领域契约引用；Payload 逐领域细化 |
| [bindings.kafka.yaml.example](bindings.kafka.yaml.example) | 仅不可变事实/行为 | `contracts/bindings/kafka-topics.yaml` |
| [bindings.rocketmq.yaml.example](bindings.rocketmq.yaml.example) | 仅商城任务/截止唤醒 | `contracts/bindings/rocketmq-topics.yaml` |

两个 `.yaml.example` 使用 JSON-compatible YAML（JSON 是 YAML 子集），以便 stdlib 离线门禁完整解析且不引入 YAML 依赖。结构是评审示例，不是 Broker provisioning 配置。名称由每个值内的待冻结绑定明确标注，不能摘去标记后部署。

## Async domain catalog

目录按领域写权威归属；`commerce/inventory` 覆盖 Trade 库存与 Go Seckill 预留的领域接缝，生产者/处理者依具体类型划分，不能因此新增独立库存服务。下列类型名是目标语义名，不是已冻结 R4 消息类型；Payload 只列稳定业务定位，不规定现有表/编码。命令表示持久执行意图，事实表示已经提交的结果；不能把 Accepted 事实当作命令落单。

| Domain owner | Contract | Kind | Stable business IDs | Producer → authority/reader |
|---|---|---|---|---|
| `ai/billing` | AICreditGranted | fact | `workspace_id, merchant_order_id, fulfillment_group_id, orderNo:lineNo` | Go Billing 账本提交 → Trade 对账/分析 |
| `ai/billing` | AISubscriptionActivated | fact | `workspace_id, merchant_order_id, fulfillment_group_id, orderNo:lineNo` | Go Billing 订阅提交 → Trade 对账/分析 |
| `commerce/trade` | CreateOrderForSeckillReservation | command | `allocation_id, reservation_id` | Go Seckill 耐久建单意图 → Trade 订单权威 |
| `commerce/trade` | CheckoutConfirmed | fact | `checkout_id, merchant_order_id` | Trade 拆单提交 → 分析/领域读模型 |
| `commerce/trade` | PaymentSucceeded | fact | `checkout_id, payment_attempt_id` | Trade Payment 确认提交 → 读模型 |
| `commerce/trade` | ExecuteAIFulfillment | command | `merchant_order_id, fulfillment_group_id, orderNo:lineNo` | Trade 任务事务 → 独立 Trade Worker 调 Billing RPC |
| `commerce/trade` | CheckPaymentDeadline | wakeup | `checkout_id` | Trade 截止意图 → Trade 重读 SQL/渠道核查 |
| `commerce/trade` | CheckAfterSaleDeadline | wakeup | `refund_id` | Trade AfterSale 退货/售后超时意图 → Trade 重读 SQL 售后状态、期限与阶段结果；超时不直接退款或取消 |
| `commerce/trade` | SubmitRefund | command | `refund_id, merchant_order_id, lineNo` | Trade AfterSale 原退款意图 → Trade Payment |
| `commerce/trade` | RefundSucceeded | fact | `refund_id, merchant_order_id, lineNo` | Trade 退款确认提交 → 分析/后续补偿对账 |
| `commerce/inventory` | SeckillReservationAccepted | fact | `allocation_id, reservation_id` | Go Seckill 耐久预留结果 → 读模型/对账 |
| `commerce/inventory` | ReleaseSeckillReservation | command | `allocation_id, reservation_id` | Trade 已确认建单失败/关闭 → Go Seckill 释放 |
| `commerce/marketing` | CouponClaimed | fact | `subject_id, coupon_instance_id` | Core 用户券耐久提交 → 分析 |
| `commerce/marketing` | CheckCouponExpiry | wakeup | `coupon_instance_id` | Core 领券/解锁后到期意图 → Core 重查 SQL 有效期与 AVAILABLE 状态；无 Checkout 关联 |
| `commerce/marketing` | CheckCouponLockDeadline | wakeup | `coupon_instance_id, checkout_id` | Core 锁券截止意图 → Core 重查原锁/版本及 Trade 支付；未知继续锁定，不凭唤醒释放 |
| `commerce/marketing` | CompensateCouponAfterRefund | command | `refund_id, coupon_instance_id` | Trade 已确认退款 → Core 原券补偿权威 |
| `commerce/review` | ReviewSubmitted | fact | `review_id, merchant_order_id, lineNo` | Core Review 合资格评论提交 → 读模型/分析 |
| `commerce/messaging` | ConversationDraftCreated | fact | `conversation_id, shop_id` | 隔离 Messaging 草稿提交 → 读模型 |
| `commerce/messaging` | ConversationOpened | behavior | `conversation_id` | 已认证服务器/Behavior Collector，Consent/去 PII → 分析 |

券领取后即安排 CheckCouponExpiry，不要求未锁定券虚构 checkout_id；SQL 到期时只有 AVAILABLE 可直接执行 ExpireCoupon。若已 LOCKED 则该唤醒不直接释放/到期，转锁/支付核查。CheckCouponLockDeadline 绑定原 checkout_id，核对当前锁版本、Trade 确认无扣款/可释放后，按有效期执行 ReleaseCouponLock 或 ExpireReleasedCoupon；支付未知仍保留锁，已付走原核销/退款规则，旧锁唤醒不能解除新锁。

后续真实领域目录沿用 `contracts/async/ai/billing/`、`contracts/async/commerce/trade/`、`inventory/`、`marketing/`、`review/`、`messaging/`；不建立 async/kafka 或 async/rocketmq。共享信封无运输字段，领域 Payload 也禁止夹带运输配置。

## Envelope and idempotency

- `event_id` 是生产者在耐久 Outbox/意图内分配的不可变记录 ID，命令、事实、唤醒、行为都携带；重投、重排、回放保留它。`business_id` 是稳定业务意图/结果 ID，`idempotency_key` 是业务执行/事实去重锚；聚合由 `aggregate_id`、`aggregate_version` 定位。版本、时间、生产者与领域所属也必需。
- Broker Message ID/Offset 永不作业务幂等键。两次不同记录可能引用同一业务意图；业务去重以权威保存的键和命令哈希/对象/版本判断，而不是只检查消息 ID。AI 履约始终 `orderNo:lineNo`；重复投递/认领 generation 不生成新的权益键。
- CreateOrderForSeckillReservation 与 SeckillReservationAccepted 是不同 ID 的命令和事实，均带 `allocation_id`、`reservation_id`。Trade 用 reservation 唯一关联订单；消息到达不等于订单创建。未知建单先 QueryOrderForReservation，绝不盲目 Release。
- `context` 整体可省略；其中 `subject_id`（旧 user_id 等价）、`workspace_id`（仅旧 AI tenant_id 等价）、`session_id` 均可选且带分类。系统命令没有用户 Session 很正常；公开行为可匿名，无需伪造主体。租户别名不放顶层、不混为商城所有者。
- `context` 是可选审计关联，不是认证令牌。消费者验证运输来源与服务身份，再重新读取对象权限/SQL 状态；没有用户上下文不意味着系统调用无须授权。原始 JWT/API Key/确认令牌、私聊文本和无必要 PII 不进入信封/分析。
- 信封 JSON Schema 仅检查公共形状，`payload` 留给领域类型闭合；离线工具不是通用 JSON Schema 引擎、不验证运行消息或证明 Exactly-once。真实领域 Payload 与兼容策略须在 R4 冻结后审查。

## Synchronous boundaries

- Principal 是 Interceptor/服务端构造的已验证上下文，不允许客户端将相同字段上传后变成身份。验证 issuer/Audience/签名/期限；动态 ShopMember、Workspace Member、订单归属各查自身权威，不逐请求同步调用 Keycloak。
- AllocateInventoryToSeckill：Trade 创建 `allocation_id` 并排除普通可售量；Seckill 接收同一稳定凭据，不超拨。ReserveSeckill：Go Seckill 创建 `reservation_id`，绑定划拨/数量/版本。CreateOrderForSeckillReservation：Trade 单一写最终订单；ConfirmCheckout：按 `checkout_id` 拆 Merchant/Shop 子订单和 physical/AI-credit/subscription 组，仅 RMB 最小单位整数、不可变行金额/优惠/运费快照。没有佣金/应收/提现或税费引擎。
- ReleaseSeckillReservation：先权威确认失败/关闭/未落单，结果未知不释放；活动仍开放回活动池，结束后回 Trade 总账。保留原 ID 与数量并查询确认，不双回补。
- AI Credit/Subscription Fulfillment：Trade 支付提交同事务保存任务/Outbox → RocketMQ 唤醒独立 Worker → 受保护 Billing RPC；Java 不写 Billing 表。Billing 账本和耐久幂等结果同事务，Kafka 只发布已提交账务事实；未知用原键查询重试。Workspace 使用 Billing 已确认受益关系，不信 body 候选 Workspace。
- 多行/数量组仅给未取消单位授权益；取消单位有耐久取消结果。FinalizeAIGroup 汇总无未决/未知的交付与取消结果，L1 取消/L2 交付可 DELIVERED，但不向 L1 补授；全部取消走 CANCELLED。退款 `refund_id` 与 Billing 冲正和渠道阶段分离，未知保留预算/原键，不预设可退款额或负余额。

## Agent tool pairs

沿用 Task 4 的四类写能力与状态机命令，统一采用 Preview/Confirm 前缀；CartMutation 是购物车变更语义，不扩大工具能力。ConfirmRequest 共用结构，但 RPC、规范化意图和 token 中的 tool 名必须相同，防止跨工具重用。

| Capability | Preview | Confirm | Authority/action |
|---|---|---|---|
| 购物车变更 | PreviewCartMutation | ConfirmCartMutation | Trade / Cart；只变购物车，不下单付款 |
| 领券 | PreviewClaimCoupon | ConfirmClaimCoupon | Core / Marketing；执行 ClaimCoupon |
| 创建私聊草稿 | PreviewCreateConversationDraft | ConfirmCreateConversationDraft | 隔离 Messaging；执行 CreateConversationDraft，不自动发送 |
| 创建退款/退货申请 | PreviewRequestAfterSale | ConfirmRequestAfterSale | Trade / AfterSale；执行 RequestAfterSale，不审批退款 |

LLM 只给结构化候选意图。服务重查价格、库存、权限、状态和版本，生成规范化预览/命令哈希；用户明确确认后发一次性令牌，绑定主体、tool、对象、命令哈希、版本和期限。Confirm 再重查守卫，令牌消费与本地命令/幂等结果同事务；同键同意图仅返原结果，同键异意图或同 token 新键拒绝。过期/改版/撤销成员/替换对象重新预览确认。AI 无权直接批准退款、改价或商家审批；Langfuse Trace 只关联独立业务审计，不是授权权威。

## Review Focus

- `python3 -m unittest tools.verify.tests.test_platform_plan_docs -v` 与 `make verify-platform-plans` 检查目录归属、结构、局部 Binding 标记、无字段号、可选分类上下文、稳定 ID、四组 Preview/Confirm 与认证边界；不等于运行接缝验收。
- 后续运行负测：伪造 body ID、不同 issuer/服务 Audience、成员撤销、token 跨工具/对象/新键重用、过期/版本变更；同预留重复建单、建单成功回包丢失、活动结束回补；支付未知和 ACK 丢失、Billing 同键重试、多行部分取消、分析不可用。
- RocketMQ 只执行商城命令/截止核查，早到/迟到/重复/乱序均重读 MySQL，不复活终态；超出可用延迟窗口留 SQL 再唤醒。无自动 Kafka/RocketMQ 双发或失败跨 Broker 回退；失败隔离保留原文、业务锚和审计。消费 ACK 仅在业务事务/耐久隔离提交后，依赖故障/结果未知不假 ACK。
