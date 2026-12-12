# 交易、营销与互动状态机规格

> 状态：目标状态机验收规格；pre-R4 文档准备，不是已部署实现
>
> 权威：[已批准总体设计](../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md) §6、§7、§9、§11；术语见[身份模型](identity-workspace-model.md)，聚合见[商城模型](commerce-aggregate-model.md)。

## Global Constraints

- 不修改产品代码、Proto、Schema、Compose、CI、R4 worktree，不提交。本文件不冻结 R4 现有状态字段或运输绑定；以下状态名为后续目标契约语义。
- 所有跨域调用为受认证 API/事实，不能跨 Schema 写入或 Join；每个表中 Transaction writes 只列当前领域的本地事务。远端成功必须经权威查询/结果确认后才能本地推进。
- `∅` 表示对象尚不存在；枚举列表用逗号而非 Markdown 竖线。每行均列前态、命令、守卫、事务写、Outbox、后态、终态、幂等键和补偿/对账；`YES` 仅表示该聚合生命周期终止，不代表所有派生任务都已确认。

```normative
subject: rocketmq-state-authority
polarity: forbid
claim: RocketMQ 不是状态权威，MySQL 条件状态转换才是权威。
```

## Transition authority

RocketMQ 只唤醒，MySQL 条件状态转换为权威。RocketMQ 不是状态权威，MySQL 才是状态权威。处理器读取当前状态、聚合版本、截止和授权，条件更新成功后把业务写、去重结果、审计和 Outbox 同事务提交；条件不满足只返回已持久结果或拒绝，不凭消息时间/重投次数直接推进。

- Outbox 每条记录是一个所属领域的命令意图或不可变事实；表内写明 RocketMQ 任务与 Kafka 事实。二者语义不同，不是同一任务双发，不自动 Kafka/RocketMQ 回退。
- 消息消费在事务提交或耐久隔离成功后才 ACK。依赖故障/结果未知不能假 ACK；重投读取同一幂等结果。Broker Message ID/Offset 不作业务幂等键，使用稳定聚合 ID + 业务命令/版本或已有 `orderNo:lineNo`。
- 定期对账扫描 MySQL 截止、待提交/结果未知、Outbox 未投递和远端状态；停机、提前、迟到、重复、乱序投递均收敛到权威条件。不依赖延迟消息恰好送达，不自动复活终态。
- 幂等记录绑定主体、对象、规范化命令哈希及版本；同键不同意图拒绝。人工恢复保留原 ID/键、原文、预算和审计，只重排未完成意图，不能任意编辑终态或金额。
- 客户端取消/超时不等于渠道未扣款；未知扣款期间保持支付核查、库存/券风险占用，或在有证据的关单后对迟到成功发起同键退款。扣款不得既发货又全额退款。
- `checkout_id` 付款成功产生各 `merchant_order_id` 的生命周期；每个 `fulfillment_group_id` 独立完成；售后与 `refund_id`、补券、退款和库存回补各自保留阶段结果。Order 终态不阻止合法的独立 AfterSale，Payment 成功终态不被退款改写。

## Order

权威：Trade / Order；Checkout 管理报价/支付范围，子订单使用 `merchant_order_id`。状态：`PENDING_PAYMENT`、`PAYMENT_CHECKING`、`PAID`、`FULFILLING`、`REFUNDING`；终态：`CLOSED`、`COMPLETED`、`REFUNDED`。报价失效必须重新确认，不能修改已支付快照。

| Prior state | Command | Guard | Transaction writes | Outbox | Next state | Terminal | Idempotency key | Compensation/reconciliation |
|---|---|---|---|---|---|---|---|---|
| `∅` | ConfirmCheckout | 已验证买家；报价/价格/库存/券版本有效；跨商家拆单快照完整；预留未用 | 写 Checkout、商家子订单、行分摊及普通库存预占；记录秒杀 `reservation_id` 关联与去重 | RocketMQ 支付截止核查；Kafka 下单事实 | `PENDING_PAYMENT` | NO | `subject_id:checkout_id:confirm:version`；秒杀以 `reservation_id` 唯一落单 | Core 锁券/Seckill 预留非本地事务；建单失败查询落单后才释放，防盲目回补 |
| `PENDING_PAYMENT` | CheckDeadline | 数据库 now 达截止；支付尚无确定结果 | 条件写核查状态与支付核查任务，保留风险占用 | RocketMQ 支付查询 | `PAYMENT_CHECKING` | NO | `checkout_id:deadline:version` | 提前唤醒不变更；未知结果不当作失败，SQL 扫描重新核查 |
| `PENDING_PAYMENT, PAYMENT_CHECKING` | ApplyPaymentSuccess | Payment 权威已确认同 Checkout 金额/币种成功；库存/券可兑现；未关单 | 条件写 PAID、支付关联、各履约组任务；锁券核销意图 | RocketMQ 履约和核销；Kafka 支付关联/订单已付事实 | `PAID` | NO | `checkout_id:payment-success` | 同一 Checkout 仅一次有效扣款兑现；多尝试重复成功作为额外扣款退款，不能重复履约 |
| `PENDING_PAYMENT, PAYMENT_CHECKING` | CloseUnpaid | 到期/买家取消；渠道已确认无扣款或取消成功；未支付且版本匹配 | 写关单与库存释放、锁券释放/Seckill 释放意图 | RocketMQ 库存/券/预留释放；Kafka 关单事实 | `CLOSED` | YES | `merchant_order_id:close:version` | 释放须确认；活动仍开放回活动池，结束回 Trade；不得双回补 |
| `CLOSED` | ReconcileLatePayment | Payment 确认迟到扣款；原关闭状态不重开 | 保持 CLOSED；唯一创建关联 `refund_id` 退款意图与审计 | RocketMQ 渠道退款核查；Kafka 异常扣款事实 | `CLOSED` | YES | `checkout_id:late-success:payment-attempt` | 不自动发货；查询原退款结果，不换键重发；人工对账排除已退款 |
| `PAID` | StartFulfillment | 支付有效；组任务存在且至少一个开始执行 | 条件写订单进度与组任务认领 | Kafka 履约开始事实；无新增重复任务 | `FULFILLING` | NO | `merchant_order_id:start-fulfillment` | Worker 认领失败读取原任务；不可重复执行已完成组 |
| `PAID, FULFILLING` | CompleteOrder | 全部行/组已履约或经售后合法关闭且无未决履约；实体签收已确认 | 条件写完成时间与聚合版本 | Kafka 订单完成事实 | `COMPLETED` | YES | `merchant_order_id:complete` | 完成后合法退款只走 AfterSale，不重置支付/订单；组缺失由 SQL 对账阻断 |

### Seckill reservation order

Java Trade 把 Go 接受的 policy2 reservation 作为独立订单锚点。状态为
`PENDING_PAYMENT`、`PAID`，终态为 `CLOSED`；`released` 继续表示预留库存是否
已经归还。

| Prior state | Command | Guard | Transaction writes | Outbox | Next state | Terminal | Idempotency key | Compensation/reconciliation |
|---|---|---|---|---|---|---|---|---|
| `PENDING_PAYMENT` | ApplySeckillPaymentSuccess | 回传 tenant/provider/trade/amount 与已开支付单一致；reservation 行锁内仍未关闭 | 写 PAID、支付 SUCCEEDED、allocation `held→sold`、ledger `seckill_allocated→sold` 和唯一履约任务 | `SECKILL_FULFILLMENT_DUE` | `PAID` | NO | `reservation_id:payment-success` | 重放返回原状态，不重复出售或建任务 |
| `CLOSED` | ReconcileLateSeckillPayment | 已关闭且未支付后的支付成功；tenant/provider/trade/amount 与支付单一致 | 保持 CLOSED，条件写支付 SUCCEEDED 与唯一退款意图 | `SECKILL_REFUND_REQUIRED` | `CLOSED` | YES | `reservation_id:late-success:payment-attempt` | 迟到成功不复活订单、不履约；重放不重复退款意图 |
| `PENDING_PAYMENT` | CloseExpiredSeckillOrder | 共享同一 reservation 行锁；数据库时钟已达创建后 15 分钟 | 条件写 CLOSED/timeout，allocation `held→returned`，失效未完成支付单 | 可由 gRPC 调用方重试同一关单 | `CLOSED` | YES | `reservation_id:timeout` | 第二次关单返回同一终态；不重复归还库存 |
| `PENDING_PAYMENT` | ReleaseActiveSeckillReservation | 活动仍开放；买家放弃；尚未支付 | 条件写 CLOSED/released 和 allocation `held→returned`，`returned` 仅作累计 movement | 由 release command 驱动 | `CLOSED` | YES | `reservation_id:release` | 已支付预留不可释放；重复释放不改库存；释放单位仍可再次被活动预留 |
| `PENDING_PAYMENT` | ReleaseClosedCampaignReservation | 活动 allocation 已关闭；仍有 held 单位；尚未支付 | 条件写 CLOSED/released，allocation `held→returned`，ledger `seckill_allocated→ordinary_available` | 由 release command 驱动 | `CLOSED` | YES | `reservation_id:release` | 关活动只返回一次余量；关闭后的 held 单位也必须回普通库存 |

`PAID` reservation 的对外 `fulfilled` 是查询投影，不是第二个支付状态：唯一的
`fulfillment_task` 为 `SHIPPED`（实体）或 `DELIVERED`（AI）时，`GetOrder` 与
Go 状态读返回 fulfilled；reservation 本身仍保留 `PAID` 作为付款事实。

| Prior state | Command | Guard | Transaction writes | Outbox | Next state | Terminal | Idempotency key | Compensation/reconciliation |
|---|---|---|---|---|---|---|---|---|
| `PAID` | RequestUnfulfilledSeckillRefund | 唯一履约任务仍为 `READY`；尚未开始外部动作 | 任务 `READY→CANCELLED`；reservation `PAID→REFUNDING`；写唯一 `seckill_refund` 意图 | `SECKILL_REFUND_REQUESTED` | `REFUNDING` | NO | `seckill-refund:<order_id>` | 已 EXECUTING/UNKNOWN/FAILED/SHIPPED/DELIVERED 一律拒绝自动退款；库存保持 sold |
| `REFUNDING` | ConfirmChannelRefund | 渠道以同一 refund ref 确认成功；Worker 仍持有租约 | refund SUCCEEDED/refunded_at、reservation REFUNDED、allocation `sold→refunded`、ledger `sold→ordinary_available` 同事务 | 无；结果由退款表耐久记录 | `REFUNDED` | YES | 原 `seckill-refund:<order_id>` | 渠道未知转 UNKNOWN 退避；确定拒绝转 FAILED；已退款单位不进入活动余量 |

## Payment

权威：Trade / Payment，支付对象是 `checkout_id`。状态：`CREATED`、`SUBMITTING`、`PENDING`、`RESULT_UNKNOWN`；终态：`SUCCEEDED`、`FAILED`、`CANCELLED`。退款不是重新修改成功扣款事实，属于独立 `refund_id`。

| Prior state | Command | Guard | Transaction writes | Outbox | Next state | Terminal | Idempotency key | Compensation/reconciliation |
|---|---|---|---|---|---|---|---|---|
| `∅` | CreatePaymentAttempt | 买家归属、截止/报价有效；Checkout 未成功支付；金额仅 RMB | 写支付尝试、Checkout 关联及去重 | 无；尚未向渠道提交 | `CREATED` | NO | `checkout_id:pay:client-command` | 同键不同金额拒绝；并发尝试在 Checkout 范围串行判定 |
| `CREATED` | SubmitPayment | 仍在截止内；无已成功有效扣款；渠道请求语义稳定 | 条件写提交意图、金额/币种与渠道幂等关联 | RocketMQ 渠道提交任务 | `SUBMITTING` | NO | `checkout_id:payment-attempt:submit` | 先持久意图再调渠道，进程崩溃恢复原键，不重新创建尝试 |
| `SUBMITTING` | RecordChannelPending | 已认证 Worker 得到渠道受理但未终态结果 | 写渠道关联与查询截止 | RocketMQ 支付查询 | `PENDING` | NO | `payment-attempt:channel-pending` | 不因接口已返回就标记已付；SQL 查询补漏回调 |
| `SUBMITTING, PENDING` | RecordUnknownResult | 超时/连接断开/渠道结果不明确 | 写未知标记、查询任务与审计，不释放风险占用 | RocketMQ 支付核查 | `RESULT_UNKNOWN` | NO | `payment-attempt:unknown:query-generation` | 查询渠道原键；未知不能创建替代扣款或假失败 |
| `SUBMITTING, PENDING, RESULT_UNKNOWN` | ConfirmSuccess | 渠道签名/账户/商户引用、金额/币种核验；权威查询或有效回调成功 | 去重回调与条件写 SUCCEEDED；关联唯一有效 Checkout 支付或额外扣款退款意图 | RocketMQ 订单已付应用或迟到/重复扣款退款；Kafka 支付成功事实 | `SUCCEEDED` | YES | `payment-attempt:success`；回调事件另去重 | Checkout 已关闭则按 Order 迟到退款；不复活订单，不把重复回调当重复付款 |
| `SUBMITTING, PENDING, RESULT_UNKNOWN` | ConfirmFailure | 渠道明确拒绝且确认未扣款，不是网络故障 | 条件写失败结果与查询证据 | Kafka 支付失败事实；RocketMQ 订单截止核查 | `FAILED` | YES | `payment-attempt:failure` | 截止内新尝试须新业务命令；若发现矛盾扣款留异常事实并退款/人工核查，不改原终态 |
| `CREATED, PENDING, RESULT_UNKNOWN` | ConfirmCancel | 未提交或渠道已确定取消且无扣款；Checkout 截止/取消请求有效 | 写取消结果与证据 | RocketMQ 订单关闭核查；Kafka 取消事实 | `CANCELLED` | YES | `payment-attempt:cancel` | 取消接口超时仍保持原未知态；迟到扣款独立异常退款，不直接发货 |
| `FAILED, CANCELLED` | ReconcileContradictorySuccess | 原尝试已终态但渠道确认矛盾扣款；金额/签名核验；异常尝试自身未关联有效履约；不受其他尝试已成功/已履约影响 | 保持原 FAILED 或 CANCELLED；写该尝试异常扣款证据、唯一 `refund_id` 与核查意图，不改 Checkout 有效支付关联 | RocketMQ 异常扣款退款/人工核查；Kafka 矛盾结果事实 | `FAILED, CANCELLED`（保持原态） | YES | `payment-attempt:contradictory-success` | 仅退款该异常尝试的额外扣款；不影响有效尝试 B 的支付/履约；不复活 A 终态，不重复履约；查询原退款号排除已退款；自身关联异常则人工核查 |
| `SUCCEEDED` | ReplayCallback | 同尝试同金额的重复已确认回调 | 返回持久成功结果，保持终态；仅必要去重/审计 | 无；不重复发成功事件或履约任务 | `SUCCEEDED` | YES | 原 `payment-attempt:success` | Callback 与查询乱序不回退状态；不一致金额隔离人工核对 |

场景：A=FAILED、B=SUCCEEDED 且已履约时，A 的迟到矛盾扣款仍走 ReconcileContradictorySuccess：A 保持 FAILED、只退 A 的额外扣款；B 的有效支付关联与履约不变。A 自身已关联履约的矛盾数据需隔离核查，不以 B 已履约作为拒绝退款条件。

## Fulfillment

权威：Trade / Fulfillment；Go Billing 只写 AI 权益账本。状态：`READY`、`EXECUTING`、`RESULT_UNKNOWN`、`SHIPPED`；终态：`DELIVERED`、`CANCELLED`。隔离是任务处理属性，不制造虚假履约成功。

| Prior state | Command | Guard | Transaction writes | Outbox | Next state | Terminal | Idempotency key | Compensation/reconciliation |
|---|---|---|---|---|---|---|---|---|
| `∅` | ScheduleGroup | Order 同事务确认已付；行类型/数量/受益 Workspace 快照齐全 | 支付应用事务内写 `fulfillment_group_id`、行任务和去重 | RocketMQ 履约唤醒 | `READY` | NO | `fulfillment_group_id:schedule` | 支付已付但组缺失由权威扫描修复原任务，不能修改支付快照 |
| `READY` | ClaimGroup | 任务版本有效；支付成功；组未取消；服务身份有效 | 条件写执行认领、租约和原业务幂等键 | 无；执行既有任务 | `EXECUTING` | NO | `fulfillment_group_id:claim:generation` | 租约过期查询远端结果再恢复；认领 generation 不是权益新键 |
| `EXECUTING` | ConfirmPhysicalShipment | physical 组；授权 Shop Order Operator；物流记录/数量合法 | 写发货及物流快照、去重结果 | Kafka 发货事实 | `SHIPPED` | NO | `fulfillment_group_id:ship:command` | 简单物流接口；未知提交查原发货记录，不能重复生成发货单 |
| `SHIPPED` | ConfirmReceipt | 买家确认或权威物流/约定规则证据；未退货冲突 | 条件写签收与组完成 | Kafka 实体履约完成；RocketMQ 订单完成核查 | `DELIVERED` | YES | `fulfillment_group_id:receipt` | 超时签收规则需快照，不凭早到 MQ 标记签收；退货另走 AfterSale |
| `EXECUTING` | ConfirmAIDelivery | AI-credit/subscription；Go Billing 只确认未取消单位的原幂等结果及授权 `workspace_id`；取消单位必须有耐久取消记录 | 只写对应未取消单位的权益确认，不写组完成或 Billing 表 | Kafka 行交付事实；RocketMQ AI 组汇总核查 | `EXECUTING` | NO | 每行 `orderNo:lineNo` | Billing 账本同事务去重并发 Kafka 事实；取消单位不能为了组完成而被授予权益；Java 不重复充值/激活 |
| `EXECUTING, RESULT_UNKNOWN` | FinalizeAIGroup | AI-credit/subscription；全部未取消单位已确认交付且取消单位有耐久取消结果；无未决/未知单位；至少一个交付单位 | 条件写组完成与行数量汇总版本，不调用 Billing 授权 | Kafka 履约完成；RocketMQ 订单完成核查 | `DELIVERED` | YES | `fulfillment_group_id:finalize:unit-results-version` | 取消单位绝不授予权益；已交付+已取消等于组原数量；全部取消走 CancelUnexecutedGroup，待执行或未知单位阻断汇总 |
| `EXECUTING` | RecordDeliveryUnknown | Billing/物流请求超时，副作用是否成功不明确 | 写未知结果与查询证据/任务 | RocketMQ 履约查询 | `RESULT_UNKNOWN` | NO | `fulfillment_group_id:query:generation`；外部仍为原行/发货键 | 同一幂等键查询重试；已成功行不重做，长期未知耐久隔离和人工恢复 |
| `RESULT_UNKNOWN` | ResumeDelivery | 原键查询确认成功或确认未执行且允许重试 | 写已确认行或恢复执行认领 | RocketMQ 未完成行重试；无重复已完成行任务 | `EXECUTING` | NO | 原 `orderNo:lineNo` 或发货键 | 完成需再应用确认命令；不同结果不得用新键强行补发 |
| `READY, EXECUTING, RESULT_UNKNOWN` | CancelUnexecutedLines | 售后获准行/数量确认未执行且无远端未知；其他行仍需履约 | 只写指定行/数量取消结果、售后关联与预算；保持原组状态 | Kafka 行取消事实；RocketMQ 未取消行履约/售后退款准备 | `READY, EXECUTING, RESULT_UNKNOWN`（保持原态） | NO | `refund_id:lineNo:cancel-quantity` | 不取消整个混合/多行组；已执行单位走退货/冲正，整组完成按行结果汇总 |
| `READY, EXECUTING, RESULT_UNKNOWN` | CancelUnexecutedGroup | 售后已获准全部行；全部行确认未发货/未授予权益且无外部未知结果 | 条件写取消、售后关联与未履约数量 | Kafka 履约取消；RocketMQ 售后退款准备 | `CANCELLED` | YES | `fulfillment_group_id:cancel:refund_id` | 已交付权益须 Billing 冲正、已发货须退货；不能将已成功权益冒充未执行 |

场景：同一 AI 组 L1 取消、L2 已交付，L1 耐久取消结果与 L2 Billing 确认使 FinalizeAIGroup 可进入 DELIVERED（表示该组已收敛，不表示取消单位获授权益）；绝不调用 Billing 给 L1 补授。只要还有待执行或 RESULT_UNKNOWN 单位，汇总被阻断；全部单位取消则仅走 CANCELLED。

## AfterSale

权威：Trade / AfterSale 与本地 Payment 退款意图；`refund_id` 稳定关联订单行/数量（item/quantity）、金额分摊、渠道和 Billing 阶段结果。状态：`REQUESTED`、`APPROVED`、`RETURN_PENDING`、`REFUND_PREPARING`、`REFUNDING`、`REFUND_UNKNOWN`；终态：`REJECTED`、`CANCELLED`、`SUCCEEDED`。未知不是失败终态。

| Prior state | Command | Guard | Transaction writes | Outbox | Next state | Terminal | Idempotency key | Compensation/reconciliation |
|---|---|---|---|---|---|---|---|---|
| `∅` | RequestAfterSale | 已验证买家归属；已支付行；数量/期限/资格符合快照；剩余预算足够 | 写 `refund_id`、申请与 item/quantity、退款预算占用、分摊快照及去重 | RocketMQ 售后截止；Kafka 申请事实 | `REQUESTED` | NO | `subject_id:merchant_order_id:aftersale-command` | 并发申请事务争用预算；AI 工具须确认令牌，不能自动审批 |
| `REQUESTED` | RejectAfterSale | 授权店铺 Customer Service/平台例外审批；理由/规则有效 | 条件写拒绝、审计和预算释放 | Kafka 售后拒绝事实 | `REJECTED` | YES | `refund_id:reject:version` | 仅未执行退款可释放预算；申诉作为新受审案件，不修改已拒绝结果 |
| `REQUESTED` | CancelRequest | 买家归属；尚未审批执行；无远端退款意图 | 条件写取消与预算释放 | Kafka 取消事实 | `CANCELLED` | YES | `refund_id:cancel` | 重放不重复释放；已经执行则拒绝取消，不假装回滚渠道 |
| `REQUESTED` | ApproveAfterSale | 人工/规则授权明确；数量/金额与原快照相符；AI 无审批权 | 写审批、退货要求与后续步骤 | RocketMQ 退货等待或退款准备；Kafka 审批事实 | `APPROVED` | NO | `refund_id:approve:version` | 不等同渠道退款；运费/补券/AI 冲正按快照，规则缺失阻断执行 |
| `APPROVED` | AwaitReturn | physical 已发货且批准规则要求退货 | 写退货期限/地址快照及任务 | RocketMQ 退货/售后超时核查 | `RETURN_PENDING` | NO | `refund_id:await-return` | 超时重读 SQL 并人工/规则判定，不能早到消息直接退款或取消 |
| `APPROVED, RETURN_PENDING` | PrepareRefund | 无需退货或收货验收确认；未履约任务已安全取消；AI 行冲正资格获 Billing 确认 | 写退款准备意图、库存回补/AI 冲正阶段及原键 | RocketMQ Billing 冲正或库存核查及退款准备 | `REFUND_PREPARING` | NO | `refund_id:prepare`；Billing 冲正 `refund_id:lineNo:reverse` | 外部冲正未知先查询；拒绝/已消耗权益转人工，不预设允许负余额 |
| `REFUND_PREPARING` | SubmitRefund | 资格、库存/权益阶段已明确；金额不超占用预算；渠道原意图稳定 | 写退款渠道提交意图、金额/币种、阶段结果 | RocketMQ 渠道退款任务 | `REFUNDING` | NO | `refund_id:channel-refund` | 跨 Billing/渠道非原子；单方成功另一方失败保留阶段证据，不能二次冲正 |
| `REFUNDING` | RecordRefundUnknown | 渠道超时/断连或结果未确定 | 写未知状态、查询任务，保持数量/金额占用 | RocketMQ 退款查询 | `REFUND_UNKNOWN` | NO | `refund_id:query:generation`；外部原退款键 | 不换 `refund_id` 或先释放预算；定期对账原渠道引用 |
| `REFUNDING, REFUND_UNKNOWN` | ConfirmRefund | 渠道核验同原退款号/金额成功；必要 Billing/库存步骤已确认 | 写成功、数量/金额已退累计、释放处理中占用、补券资格快照和待补券意图 | Kafka 退款成功；RocketMQ Core 补券和订单完成核查 | `SUCCEEDED` | YES | `refund_id:success`；补券 `refund_id:coupon-compensation` | Core 幂等补券独立确认；成功售后终态不等于补券已完成，扫描待补偿意图 |
| `REFUNDING, REFUND_UNKNOWN` | ReconcileRefundFailure | 渠道明确未退款；阶段结果已记录；允许原键重试或需人工 | 保持原退款意图/预算，记录失败证据、重试计划或隔离属性 | RocketMQ 原键退款重试；需人工时无自动提交 | `REFUNDING` | NO | 原 `refund_id:channel-refund` | 不删除已完成 Billing 冲正；确定放弃需审批补偿和对账后才结束，不用网络错误标成功 |

## Coupon

权威：Commerce Core / Marketing 的用户券台账；Redis 抢券 Lua 仅准入，Trade 不能写券表。状态：`AVAILABLE`、`LOCKED`；终态：`REDEEMED`、`EXPIRED`、`VOIDED`。补券创建新券权益或按冻结补偿规则处理，原核销事实不自动改回 AVAILABLE。

| Prior state | Command | Guard | Transaction writes | Outbox | Next state | Terminal | Idempotency key | Compensation/reconciliation |
|---|---|---|---|---|---|---|---|---|
| `∅` | ClaimCoupon | 已验证 Customer；模板/活动有效、资格和限领取满足；准入不超持久预算 | 原子写用户券、领取计数、去重和审计 | Kafka 领券事实；RocketMQ 到期核查 | `AVAILABLE` | NO | `subject_id:coupon-template:claim-command` | Redis 成功不等于已领券；未持久化结果用原领取键查询/重试 |
| `AVAILABLE` | LockCoupon | 买家归属；有效期/适用商品及价格快照有效；未被占用 | 条件写 `checkout_id` 锁定、锁截止和规则版本 | RocketMQ 锁券截止核查；Kafka 锁券事实 | `LOCKED` | NO | `coupon-instance:checkout_id:lock` | Trade 建单失败用原锁定意图释放；未知锁定先查 Core，不能另锁同券 |
| `LOCKED` | RedeemCoupon | 已认证 Trade；对应 Checkout 已有效付款；锁定关联匹配 | 条件写核销、订单引用和规则快照 | Kafka 核销事实 | `REDEEMED` | YES | `coupon-instance:checkout_id:redeem` | 核销迟到查询付款权威；不能到锁截止仅按消息直接释放已付券 |
| `LOCKED` | ReleaseCouponLock | Trade 确认未支付且关闭/失败；无支付未知；券有效期未过 | 条件解除原 Checkout 锁定 | Kafka 释放事实；RocketMQ 券到期核查 | `AVAILABLE` | NO | `coupon-instance:checkout_id:release` | 重复/乱序释放只作用原锁；新的锁不能被旧消息解除 |
| `AVAILABLE` | ExpireCoupon | SQL now 达有效期；无锁/核销 | 条件写到期事实 | Kafka 券到期事实 | `EXPIRED` | YES | `coupon-instance:expire` | 提前唤醒无副作用；停机由 SQL 到期扫描补齐 |
| `LOCKED` | ExpireReleasedCoupon | 有效期已过；Trade 确认无扣款且锁可释放 | 条件写锁解除和到期 | Kafka 到期/释放事实 | `EXPIRED` | YES | `coupon-instance:checkout_id:expire-release` | 付款未知继续 LOCKED 并核查；已付仍执行原核销/退款规则，不凭消息过期 |
| `AVAILABLE` | VoidCoupon | 授权 Platform Operator/Admin；合法治理理由；未锁定/核销 | 写作废与治理审计 | Kafka 作废事实 | `VOIDED` | YES | `coupon-instance:void:command` | 锁定/已付券治理必须先协调 Trade，不能直接减少已确认折扣 |
| `REDEEMED` | CompensateCouponAfterRefund | `refund_id` 已成功；原核销匹配；冻结补券规则确认数量退款资格 | 保持原 REDEEMED；写退款补偿去重和新券权益（若规则允许）、资格与到期快照 | Kafka 补券事实；RocketMQ 新券到期；不允许时记录不补结果 | `REDEEMED` | YES | `refund_id:coupon-instance:compensation` | 部分退款不默认补整券；查询 Core 补偿结果，不能原券复活加新券双补 |

## Review

权威：Commerce Core / Review；Trade 提供已购/已履约/退款资格事实或 API，禁止跨 Schema Join。状态：`PENDING_MODERATION`、`PUBLISHED`、`HIDDEN`；终态：`REJECTED`、`REMOVED`。已发布可被治理，不称其为不可变终态。

| Prior state | Command | Guard | Transaction writes | Outbox | Next state | Terminal | Idempotency key | Compensation/reconciliation |
|---|---|---|---|---|---|---|---|---|
| `∅` | SubmitReview | Customer 主体；Trade 已购资格及订单行/数量快照有效；无重复评论；内容合规 | 写评论、已购资格证据、内容版本与去重 | Kafka 评论提交事实；审核意图留本地 Outbox | `PENDING_MODERATION` | NO | `subject_id:merchant_order_id:lineNo:review-command` | Trade 不可用不伪造资格；重复提交查持久记录，资格唯一性防刷 |
| `PENDING_MODERATION` | PublishReview | 授权审核/治理流程；内容版本匹配、资格有效 | 条件写发布与审计 | Kafka 评论发布事实 | `PUBLISHED` | NO | `review-object:publish:version` | 迟到审核只作用同版本，不能覆盖新内容或已移除状态 |
| `PENDING_MODERATION` | RejectReview | 授权 Platform Operator/Admin；合规理由与证据 | 条件写拒绝结果与审计 | Kafka 评论拒绝事实 | `REJECTED` | YES | `review-object:reject:version` | 申诉/重新提交作为独立受审意图，不能重放旧批准复活终态 |
| `PUBLISHED` | ReplyAsMerchant | Shop Customer Service/授权管理成员；评论的 Shop 归属相符；回复内容合规 | 写商家回复、版本和审计，不改买家内容/评分 | Kafka 商家回复事实 | `PUBLISHED` | NO | `review-object:shop_id:reply-command` | 不能伪造买家评论或回复别店；修改回复重新走内容规则 |
| `PUBLISHED` | HideReview | 授权平台治理；举报/违规证据和理由有效 | 写隐藏状态与治理审计 | Kafka 评论隐藏事实 | `HIDDEN` | NO | `review-object:hide:version` | 报表投影最终收敛；商城显示以权威状态为准，不让分析故障阻塞治理 |
| `HIDDEN` | RestoreReview | 授权平台复核；证据通过且当前版本匹配 | 条件写恢复发布与审计 | Kafka 评论恢复事实 | `PUBLISHED` | NO | `review-object:restore:version` | 仅 HIDDEN 可恢复，REMOVED/REJECTED 不自动复活 |
| `PENDING_MODERATION, PUBLISHED, HIDDEN` | RemoveReview | 作者合法撤回或平台治理；对象权限/版本有效 | 写移除状态、留存/脱敏标记及审计，不删除资格去重锚 | Kafka 评论移除事实 | `REMOVED` | YES | `review-object:remove:command` | 异步投影/内容清理可重试；不能以删除幂等锚造成再次发布 |

## Conversation

权威：隔离的 Commerce Messaging 表空间/模块；AI Agent 的旧 AI Tenant 会话仅映射 `workspace_id`，不赋予商城私聊权限。状态：`DRAFT`、`ACTIVE`、`BLOCKED`；终态：`CLOSED`、`PURGED`。消息发送、举报和留存任务有独立去重/审计。

| Prior state | Command | Guard | Transaction writes | Outbox | Next state | Terminal | Idempotency key | Compensation/reconciliation |
|---|---|---|---|---|---|---|---|---|
| `∅` | CreateConversationDraft | 已验证主体；目标 Shop 公开且允许联系；参与者由权威关系解析；AI 写需确认 | 写草稿、参与者与去重，附件引用仅允许授权范围 | Kafka 私聊草稿事实；无自动发送消息 | `DRAFT` | NO | `subject_id:conversation-create-command` | 不信模型传入参与者 ID；重复草稿返回原结果 |
| `DRAFT` | OpenConversation | 发起者归属、目标资格仍有效、参与者未屏蔽 | 条件写激活、授权参与者快照与审计 | Kafka 会话发起事实 | `ACTIVE` | NO | `conversation-object:open:version` | Shop 成员变更需重查当前可处理成员，草稿快照不是永久授权 |
| `ACTIVE` | SendMessage | 当前参与者或获准 Shop Customer Service；屏蔽/治理/留存边界允许；附件有权限 | 写消息、去重、内容审核意图与审计 | Kafka 消息事实（去 PII）；本地 Outbox 通知意图 | `ACTIVE` | NO | `conversation-object:subject_id:client-message-command` | 发送 ACK 丢失返回已存消息；不重复发，不把通知投递当消息已存权威 |
| `ACTIVE` | BlockConversation | 参与者依法屏蔽或 Platform Operator/Admin 有治理理由 | 写屏蔽/治理状态、理由与审计 | Kafka 屏蔽事实 | `BLOCKED` | NO | `conversation-object:block:command` | 重投不扩大参与者；BLOCKED 拒绝新发送，已存消息按独立留存处理 |
| `BLOCKED` | UnblockConversation | 原屏蔽者解除或平台复核授权；参与者仍有效 | 条件解除屏蔽并审计 | Kafka 解除屏蔽事实 | `ACTIVE` | NO | `conversation-object:unblock:version` | 不能用旧 ACTIVE 事件恢复已关闭/清理会话 |
| `DRAFT, ACTIVE, BLOCKED` | CloseConversation | 参与者关闭或留存/治理规则满足；权限与版本有效 | 写关闭时间与留存截止、审计 | Kafka 会话关闭事实；本地 Outbox 留存清理意图 | `CLOSED` | YES | `conversation-object:close:command` | 再联系创建新会话，不能重开旧终态；通知/附件任务查当前权限 |
| `CLOSED` | PurgeConversationContent | 留存到期且无合法保留阻断；平台/系统治理身份有效 | 清理/脱敏内容和附件引用，保留必要去重/审计锚；写清理确认 | Kafka 清理事实（不含原内容）；本地 Outbox 附件清理 | `PURGED` | YES | `conversation-object:purge:retention-version` | 附件跨存储删除结果未知查询原任务；不删除幂等锚导致重建隐私内容 |

## Review Focus

- 必需验收：`test_state_machines_cover_coupon_refund_and_review`、`make verify-platform-plans`；离线结构检查不能证明运行时事务、ACK 或渠道成功。
- 实现测试需覆盖提前/迟到/重复/乱序 MQ、MySQL 提交后 ACK 丢失、支付取消与成功交错、未知退款不换键、券锁到期与支付交错、部分退款补券规则、已购资格、商家回复与会话参与者撤销。
- 核对所有跨域事务均为本地意图 + 权威结果；Kafka 分析/通知故障不能阻塞在线状态。未指定 SLA、税费、渠道拒付自动化、商家资金结算或未冻结 R4 字段。
