# 平台商城聚合、金额与履约模型

> 状态：目标领域规格；pre-R4 文档准备，不是已部署实现
>
> 权威：[已批准总体设计](../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md) §6、§7、§9、§11。

## Global Constraints

- 只准备领域规格；不写产品代码、Proto、Schema、Compose、CI，不操作 R4 worktree，不提交。
- MySQL 是在线可变业务状态权威；每个聚合只有一个服务写入，不跨 Schema 写或 Join。Broker/Redis 成功不能替代权威事务。
- 以下是目标语义，不是 R4 表布局、Topic、字段号或渠道契约。所有稳定 ID 沿用[身份模型](identity-workspace-model.md)。

```normative
subject: checkout-merchant-splitting
polarity: require
claim: 首版固定跨商家购物车，一个结算单必须拆分为多个商家子订单。
```

## Platform checkout

首版固定跨商家购物车，一个结算单对应多个商家子订单。Checkout → MerchantOrder → OrderLine；支付面向 `checkout_id`，不是买家分别向每个店铺支付。

- Cart 属于已验证 `subject_id`，允许多个 Merchant/Shop 的 SKU。购物车价格/库存仅为展示，结算时必须重查可售状态、价格版本、库存、优惠和权限。
- Checkout 用 `checkout_id` 绑定唯一 `buyer_subject_id`，持有版本化报价、截止和支付金额。确认后保存不可变商品、价格、优惠、运费与 AI 权益计划快照，不在支付回调中重新定价。
- MerchantOrder 用 `merchant_order_id` 关联一个 Checkout、一个 `merchant_id` 和 `shop_id`。目标采用按 Merchant/Shop 分组，同一 Merchant 的不同 Shop 可以产生不同子订单；不能把跨商家子订单合并成一张商家订单。
- OrderLine 是数量、商品/价格/优惠/运费/AI 权益快照的最小销售单位。订单行号与单号稳定，不因退款或重新展示而重排。
- 每个 OrderLine 属于一个 FulfillmentGroup，`fulfillment_group_id` 按子订单及履约类型隔离。physical（实体）、AI-credit（AI 充值余额）、subscription（月卡/订阅）可同次 Checkout，必须拆履约组，不把混合订单强行压为一次物流操作。
- checkout/order/fulfillment 的状态相互关联但不混用：支付成功不等于履约完成；一个组完成不代表其余组完成；部分售后不重置整单支付成功状态。

| Aggregate/value object | Stable reference | Write authority | Responsibility/invariant |
|---|---|---|---|
| Cart | 买家 `subject_id` 与服务内购物车定位 | Trade / Cart | 跨商家暂存，不是库存/价格权威 |
| Checkout | `checkout_id`、`buyer_subject_id` | Trade / Checkout | 商家拆单、确认快照、总额、截止与支付范围 |
| MerchantOrder | `merchant_order_id`、`checkout_id`、`merchant_id`、`shop_id` | Trade / Order | 商家处理视图、订单行、订单生命周期 |
| OrderLine | `merchant_order_id` + 稳定 lineNo | Trade / Order | 商品/价格/优惠/数量/运费/AI 计划快照 |
| FulfillmentGroup | `fulfillment_group_id`、`merchant_order_id` | Trade / Fulfillment | physical/AI-credit/subscription 各自履约状态与重试 |
| OrderLineAmountAllocation | Checkout/子订单/行与分摊版本 | Trade / Checkout、Payment、AfterSale | 行级支付/优惠/运费分摊值对象，不称为活动 `allocation_id` |
| Inventory Allocation | `allocation_id` | Trade / Inventory | 活动库存划拨，不是商家资金分账 |
| Seckill Reservation | `reservation_id`、`allocation_id` | Go Seckill | 划拨范围内预留；Trade 幂等建单 |
| Payment attempt | `checkout_id` + 稳定支付尝试定位 | Trade / Payment | 渠道提交、回调去重、金额与支付状态 |
| AfterSale/Refund | `refund_id`、订单行与数量 | Trade / AfterSale、Payment | 资格、数量预算、审批、退款意图与渠道对账 |

## Money and refunds

首版仅人民币（RMB），不实现税费引擎。简单运费接口只提供报价和快照，首版使用简单模板；不引入跨境税务、多币种或完整渠道拒付自动化。

- 金额以人民币最小单位整数计算，不能以浮点数累计。行支付额 = 商品总额 − 行优惠分摊 + 行运费分摊；Checkout 应付额等于所有行支付额之和，商家子订单也必须守恒。
- 优惠与运费按明确、版本化分摊规则形成不可变行快照；取整尾差按稳定行顺序分配，行优惠不得超商品额，运费非负。后续契约需要携带报价/分摊版本，本任务不填写实现字段。
- 报价运费接口输入经授权的收货信息、SKU/数量和分组，返回金额、模板版本与有效范围；失效重新报价要求买家重新确认，不静默改已付订单。
- 首版支持订单项和数量级部分退款（item/quantity partial refund）。申请关联 `refund_id`、原订单行和明确数量，不能只上传一个脱离订单行的任意金额。
- 行数量与金额预算同时约束：累计成功及进行中退款占用不得超过已付数量/行支付额；重复申请复用同一意图，竞争申请在 MySQL 条件事务内争用剩余预算，不能各自以旧读取结果退款。
- 每单位支付/优惠/运费按照确认快照拆分，尾差固定于稳定单位顺序；分多次退款与一次全额退款的累计值一致。退货、运费是否可退、优惠补偿按购买/售后时冻结且可审计的规则快照判断，不发明统一全退运费或所有部分退款都补整张券的规则。
- 现金退款成功与库存回补、券补偿、AI 权益冲正分开跟踪。售后审批不是渠道退款成功；不明确结果保持处理中并查询渠道/Billing，不能释放已占预算再换新退款号重发。
- 分摊仅用于订单金额、履约和退款，不构成商家资金结算账本。首版不实现平台佣金、商家应收余额、结算周期、提现或真实分账/打款；不能从订单分摊推导可提现余额。后续如需这些能力，另设 Merchant Settlement/Ledger 设计。

## Inventory authority

商品内容、商家归属与发布价/价格版本由 Commerce Core / Catalog、Pricing 持有；普通可售库存、预占和扣减由 Trade / Inventory 持有；Go Seckill 只持有已划拨活动运行态和高并发预留。单一写权威禁止双方同时写最终订单或同时销售同一划拨量。

- 活动开始前 Trade 划拨明确数量并生成稳定 `allocation_id`；普通销售可售量排除已划拨量，Go Seckill 不能超划拨量预留。
- Go Seckill 生成稳定 `reservation_id`，绑定划拨与预留数量。Trade 以该预留幂等落单，持久记录订单对应关系；未知结果先查是否已落单，不能盲目释放。
- 建单失败或超时通过 RocketMQ 请求释放；活动仍开放时回活动池，活动结束后回 Trade 总账。释放意图与确认可重试，不允许库存双回补。
- 双方按划拨、已预留、已落单、释放中和已归还事实定期对账；故障隔离或人工恢复保持原 ID、数量和审计，不通过编辑消息制造新库存。
- 普通预占成功与 Checkout/子订单写入在 Trade 事务边界内守恒；跨 Core 锁券与 Seckill 预留不做跨 Schema 事务或 Join，以稳定意图、查询和补偿协议收敛。

## AI fulfillment

支付成功后 Trade 同事务写 FulfillmentGroup 任务和 Outbox，RocketMQ 唤醒独立 Trade Worker；Worker 使用 `orderNo:lineNo` 调用 Go Billing 增加 AI 余额或激活订阅。Billing 耐久幂等结果与账本同事务提交，产生 Kafka 账务事实；Trade 获得确认后标记对应行/组履约完成。

- Java 不直接写 Billing 表。Billing 权益与账务权威独立于 Trade 的任务状态，支付成功不能在 Java 自行伪造余额成功。
- 每个 AI 行保存目标 `workspace_id` 与获准受益关系快照，来源为 Billing 确认的 Member/API Key/服务上下文；目标权益只使用 Billing 已确认的受益关系，不能使用客户端字段。
- 不明确结果使用同一幂等键重试和对账；Billing 超时、消息重投、Trade 提交/ACK 失败均不能造成重复充值或重复订阅激活。
- 混合履约中实体发货和 AI 权益不共用幂等键。一个组失败不能重复执行已完成组；运维只能重排原意图，不自动重开已完成终态。
- AI 退款涉及已消耗余额/订阅时，Trade 调 Billing 的冲正资格与结果接口；按冻结权益/退款规则执行。不预设可退款金额、负余额策略或任意撤销已消耗权益；不可自动处理的案件进入人工审核，不把渠道退款假装成 Billing 冲正成功。
- 一个组含多行/数量时，售后只锁定获准退货/退款单位，未申请的行继续正常履约；整组 CANCELLED 只用于所有行都确认未执行且全部获准取消的情形。部分取消/冲正结果保留在行/数量台账，不把部分退款误标为整组取消。AI 组完成按全部未取消单位的 Billing 确认加取消单位的耐久取消结果汇总，且无待执行/未知单位；由 FinalizeAIGroup 明确写组完成。L1 取消、L2 已交付时允许汇总 DELIVERED，但取消单位绝不授予权益；该终态表示组收敛而非每单位均获权益。
- Billing 冲正与渠道退款不能原子提交：保留 `refund_id` 关联、各阶段状态及查询证据；确定拒绝前才能取消未执行意图，结果未知则隔离并对账，不能换键重复执行。

## Ownership and contracts

| Boundary | Owns mutable state | Reads other authority via | Must not do |
|---|---|---|---|
| Commerce Core | Profile、Merchant/Shop/ShopMember、Catalog/Pricing、用户券、Review | Trade 已购与订单事实/API；Messaging 隔离模块 | 写 Trade 库存/订单，向订单分摊注入商家资金结算 |
| Trade | Inventory、Cart、Checkout、Order、Payment、Fulfillment、AfterSale | Core 商品价/锁券接口；Seckill 预留；Billing 权益接口 | 跨 Schema Join/写 Billing、自动批准所有退款 |
| Go Seckill | 已划拨库存运行态、预留与恢复 | Trade 划拨/落单/释放确认接口 | 写最终订单、支付、普通可售库存总账 |
| Go Billing | Workspace AI 余额、套餐/订阅、账本、预扣与对账 | 已认证 Trade 履约/冲正意图 | 拥有商家应收或商城人类密码/Session |

异步契约按领域目录组织：Trade/Inventory/Marketing/Review/Messaging 与 AI Billing 各归所属边界；业务 Schema 不随 Kafka/RocketMQ 切换搬目录。事件信封使用稳定 `event_id`、聚合标识/版本和时间；Broker Message ID/Offset 不作业务幂等键。Kafka 事实/ClickHouse 分析故障不得阻塞在线付款、退款或履约。

## Review Focus

- 验收：`test_commerce_model_requires_platform_checkout_split`，以及状态机/授权矩阵测试；`make verify-platform-plans` 为离线结构门禁。
- 后续实现场景：跨商家混合结算、分摊尾差、同一行多次/并发数量退款、未知渠道/Billing 结果、同一秒杀预留重复落单与活动结束后回补。
- 首版明确没有商家佣金、应收、结算周期、提现账本或真实渠道分账；订单分摊不能扩大首版资金边界。
