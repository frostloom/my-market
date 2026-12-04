# 商城 RocketMQ、商品销售模式与秒杀到期改价设计

## 1. 目标与范围

用户已选择 RocketMQ，要求遵循 SDD/TDD，并先展示方案、计划、MQ 范围及跨服务接入方式。这里扩展现有 R4 后端，不删除已有修复，不追求新的性能数字。

业务：同一个商品平时按普通售价购买；管理员可将其切换到秒杀，配置优惠价、活动数量、开始/结束时间。截止后恢复普通购买；仍未支付的秒杀订单恢复普通售价，付款期限固定为优惠截止时刻之后 30 分钟。已支付/已履约/已退款/已关闭订单不改价、不复活。

本轮包括：商城业务 RocketMQ 基础设施和 Go 适配器、秒杀 Kafka 迁移、普通订单履约/超时消息、商品模式与管理员 API、报价/支付版本、到期与退款耐久任务、编号/查询/失败恢复残留处理、隔离验证。提供接口及脚本演示，不建设整套 R6 前端或多商户租户平台。

## 2. 明确的决策与非目标

- **用户已决定**：采用 RocketMQ；优惠过期未付单恢复原价，再给 30 分钟付款。
- **实施选择**：分阶段迁移，最终商城业务统一 RocketMQ。Kafka 保留计费域事件及其 DLQ，不增加 RabbitMQ。
- 普通售价取 `goods.price_cent`，不是划线价 `orig_price_cent`。新活动启用时保存普通售价；后续商品改价不修改已受理秒杀事件及其待付单恢复报价的基准价格。自然截止/停止后的商品视图与新普通购买使用当前 `goods.price_cent`；活动的 `ordinary_price_cent` 只用于该活动已受理订单到期改价，不能覆盖新普通成交价。
- 时间规则采用半开区间 `[start_at, end_at)`；付款可用性在订单行锁内重新检查，不能凭页面或延时消息判断。新策略取代新活动订单的固定 15 分钟优惠过期关闭行为。
- 秒杀售罄不提前恢复普通通道。有效优惠截止 `D = min(end_at, stop_at)`，未手动停止时 `D=end_at`。管理员在自然到期之后点击停止不能延长优惠；停止时间只取服务端时间，不能接受客户端回填。
- 未来活动在开始前取消、或初始化 preparing 阶段取消，不产生优惠订单；使用同一停止/回收意图撤销准备并恢复普通模式。已经受理的 preparing 异常记录必须先核查，不通过删除 Redis/SQL 掩盖。
- 用户确认的最终付款截止固定为 `D+30min`。批量处理或创建订单晚于此时刻就按已超时处理，不从实际处理时间重新计时。
- 手动关闭、自然到期分开于库存清理 `End`：可以停止入场并恢复普通购买，随后继续处理已有订单，绝不为切换模式删除 live recovery keys。
- 库存仍按下单来源归属。恢复原价不等于新建普通订单，不再扣一次普通库存，也不释放仍由待支付订单占用的单位。
- 不使用 RocketMQ 事务消息代替业务数据库 outbox，不声称 Redis/MQ/MySQL/支付跨系统原子事务。
- 不在此轮改 Kafka 计费账务算法、不引入 Kitex/Hertz、不开展持续容量/HPA 调优。

## 3. 考虑的接入方式

1. **推荐/采用：事务 outbox + RocketMQ + 数据库截止校验**。复用现有事务与恢复经验，消息负责削峰和唤醒，数据库负责权威状态，保留补扫。
2. 只增加延时 Topic、秒杀继续 Kafka：初始改动少，但最终商城仍两套投递/重试规则；仅作为迁移阶段，非最终结构。
3. 一次性直接双写 RocketMQ 或改事务消息：迁移速度快，但数据库提交、消息不确定和支付改价交错同时变化，难以验证；不采用。

## 4. RocketMQ 与 Go 客户端

候选固定：Apache RocketMQ **5.5.1** 正式发布，官方 Go SDK `github.com/apache/rocketmq-clients/golang/v5` **v5.1.4**（tag `golang/v5.1.4`，commit `5ef95b88f0119dd644c4d3f6d87c58036c9ecb23`）。SDK 的 Go 下限 1.24，项目下限 1.26 不降低。依赖加入后仍须验证项目已有 gRPC/protobuf 的模块版本选择兼容性。

已核对源码：`Message.SetDelayTimestamp(time.Time)`、`Producer.Send(ctx, message)`、`SimpleConsumer.Receive(ctx, max, invisibleDuration)`、`Ack(ctx, messageView)`。`ChangeInvisibleDuration` 没有调用方 context，使用 SDK request timeout；适配器不得冒称可瞬时取消该调用。

执行Task1发现SDK的client manager不传递client-level连接选项。采用公开`NewRpcClient`工厂一次性初始化：首个SDK客户端创建前，在pkg/mallmq用同步保护安装不可变的全进程transport policy，捕获原factory并追加TLS/超时/ACK拦截器；同策略后续client复用，不同策略拒绝。禁止运行时替换/恢复factory、禁止其他包直接构造SDK客户端，不修改模块缓存。私有loopback/Docker验证可显式plaintext；生产必须验证证书而非SDK默认跳过验证。这个已记录裁决仍需真实收发和race门禁，不冒称仅配置即正确。

使用 NameServer/Broker/Proxy，Go 连接 Proxy 的 gRPC Endpoint；Topic 与消费组显式初始化，不能依赖生产自动建 Topic。Task1已用官方SHA512核验的5.5.1发行包构建私有linux/arm64镜像，真实NORMAL收发/ACK、不ACK重投和DELAY门禁通过；2s定时消息本轮实际2926ms，不提前。镜像注册源超时/拒绝后复用缓存Java基础层，不更换RocketMQ/SDK版本。尚未验证AMD64、生产TLS部署或HA；独立审查另列，不把单次门禁当业务迁移完成。

定时投递不是业务精确执行保证。按实际 broker 配置/官方默认约束限制单次延时窗口；设计保守只向未来 **24 小时以内**发布 DELAY 消息，更远任务留在 SQL 到窗口内再发布。过期任务直接执行/发普通唤醒，不把超范围时间交给 broker 当正确延时。重复、提前、迟到唤醒均重新读取数据库。

官方参考：
- https://github.com/apache/rocketmq-clients/tree/golang/v5.1.4/golang
- https://github.com/apache/rocketmq-clients/blob/golang/v5.1.4/golang/example/producer/delay/main.go
- https://github.com/apache/rocketmq/releases/tag/rocketmq-all-5.5.1
- https://rocketmq.apache.org/docs/featureBehavior/02delaymessage/

## 5. MQ 使用范围与 Topic

| Topic | 类型 | 生产者 | 消费者 | 职责 |
|---|---|---|---|---|
| `mall_seckill_orders_v2` | NORMAL | mall-seckill API/pending relay | mall-seckill consumer | 原子预留事件异步落库建单 |
| `mall_order_work_v1` | NORMAL | mall-order outbox relay | 独立 mall-order worker | 已支付订单履约、退款动作唤醒 |
| `mall_order_deadlines_v1` | DELAY | mall-order deadline relay | mall-order worker | 普通单付款超时；秒杀优惠恢复、最终付款超时 |
| `mall_promotion_deadlines_v1` | DELAY | mall-seckill relay | mall-seckill consumer | 停止活动入场、触发商品模式恢复与报价同步 |
| `mall_order_events_v1` | NORMAL | mall-order outbox relay | 可选通知/投影消费者 | 已提交 paid/fulfilled/closed/refunded 事件；首轮只接已有业务消费，不造空通知服务 |

Task1实测固定5.5.1的Broker拒绝点号资源名（CODE29）；RocketMQ Topic/group使用下划线，匹配`^[%|a-zA-Z0-9_-]+$`，Topic最多127字符、group最多120字符。私有门禁使用`mall_verify_task1_heartbeat`、`mall_verify_task1_normal`、`mall_verify_task1_delay`，NORMAL/DELAY消费组与对应Topic同名。这个修正只涉及RocketMQ资源名，不改事件类型、既有Kafka Topic或Broker源码。

Topic 类型不可混用。消息 envelope：`event_id`、`event_type`、`schema_version`、`aggregate_id`、`aggregate_version`、`occurred_at_ms`、`payload`；幂等键由业务事件/任务标识决定，不能把 broker message ID 当业务唯一性。`NORMAL` 与 `DELAY` producer 配置可分别复用实例。

新秒杀受理消息固定event_type=`seckill.reservation`、schema_version=2、aggregate_id=voucher、aggregate_version=1、occurred_at_ms=payload.created_ms；event_id=`seckill.reservation:`+voucher且与payload.event_id严格相同。聚合指一笔不可变预留而非活动，活动promotion_version独立保留。生产和消费双边验证身份/版本/时间；不匹配先耐久隔离，不静默修复或ACK丢弃。Legacy Kafka无版本原文不改写或回填此eventID。

ACK 规则：业务事务/幂等处理或耐久隔离记录成功之后才 ACK。失败不 ACK，保持可重投；ACK 自身失败导致重复时仍幂等。broker 接收确认只意味着受理，不意味着下游订单已创建。毒消息先写入 SQL 失败记录和原文，再 ACK；普通依赖故障不直接丢消息。

Receive批次契约：每条`Delivery.ValidationError`标记该payload验证失败，Raw与opaque Receipt仍保留用于SQL耐久隔离；正常消息该字段nil。批次返回error只表示运输/协议失败，不用毒消息合并错误阻断正常项。RequestTimeout和AwaitDuration分别为正且不超过1min，Receive预算为两者相加并服从更短caller deadline；SDK MESSAGE_NOT_FOUND正规化为空批次，其他错误保留。此变更由Task1接收审查裁决，Task3/4消费者必须按每条validation分流且不能把批次错误当作“无可用项”。

已核实 SDK v5.1.4 的 `SimpleConsumer.Ack` 在响应 status 非 OK 时仍可能返回 nil。**禁止把 nil 当作 broker 已确认**，也禁止用它推进 SQL 业务完成状态。Task1通过上述公开RPC工厂注入gRPC拦截器，验证顶层及每条Ack结果（身份/receipt/非空结果匹配），使拒绝响应返回错误；受控fake RPC必须实际使用官方SDK并走同一连接工厂，不只测试孤立validator。无法验证真实factory调用链则门禁失败，不能静默移除proof校验后继续商城迁移。不得调用SDK私有字段、反射/unsafe或新建未验证的认证RPC；无论ACK结果如何，SQL幂等和补扫都保留。

## 6. Kafka 被替代与保留部分

- 替代：秒杀 `seckill.orders` 生产者、consumer Kafka Fetch/Commit adapter、pending Kafka 重发和对应 readiness 依赖。业务 Handler 与不可变快照验证继续复用。
- 不替代：`pkg/kafka` 的计费封装；billing producer/relay/event-consumer、`billing.events` 与其 DLQ；AI 服务其他 Kafka 用法不修改。
- 普通订单当前不是 Kafka 队列：`fulfillment_tasks` 和定时扫描接入 RocketMQ 是新增消息驱动，不是替换已有普通订单 Kafka。
- 迁移不双发：部署配置选择唯一秒杀生产通道。旧 Kafka 消费者仅迁移排空期保留；停止旧入场、记录每个分区消费截止与 lag、排空旧消息/未完成 pending/outbox，再开启新版本入场。
- Redis pending 记录需要显式运输版本/策略版本。旧记录无运输字段归为 legacy Kafka，不自动改投 RocketMQ。**本轮不实现跨 MQ 兼容桥**，选择明确 drain-then-switch：旧消费者负责排空遗留 Kafka；新消费者不接管旧 Kafka backlog。每次正常停服留下的旧 pending/outbox 都必须先收敛或耐久隔离并阻断对应商品新活动。
- 切换门禁全部同时满足：旧生产入场已冻结；记录各分区最后生产边界，旧消费组已提交到边界且 lag=0；该商品旧 pending=0；未完成旧建单/回补/补偿意图=0；尚未支付 legacy 单已按显式迁移规则归一化。只看 Kafka lag=0 或只看 outbox=0 都不足以开新通道。Kafka 计费组和其他 Topic 的积压不计入商城切换门禁。
- 不删除 Kafka topic/卷/原账务消费者。保留适配器以回读旧事件，不提供会双发的自动 fallback。
- Kafka误投transport2属于确定性运输错误，按legacy既有完整坐标/原文结构化隔离日志后同步commit，不调用Persist或改库存，不反投RocketMQ；依赖故障仍原位重试。未ready的policy2建单意图保持pending和原payload/retry_count，在当前SQL执行权下将next_run_at延后30s并记录错误；create队列按next_run_at,id取有界批次，防受阻项长期饿死后续legacy。延后SQL失败回滚且显式报错，不fake done或消耗毒消息预算。
- 回退必须先停止新入场并排空/核对新通道，不能只把环境变量切回 Kafka 留两套在途消息。

## 7. 服务边界

- `pkg/mallmq`：仅运输适配器和消息协议/配置，封装官方 SDK，提供 `Publisher.Publish(ctx, topic, Envelope, deliverAt)`、`Receiver.Receive/Ack` 接缝及测试 fake；不 import 某服务 Store，不含订单业务逻辑。
- mall-seckill：活动与库存预留权威、入场模式、pending、不可变受理事件、库存归还与对账；消费者独立进程。
- mall-order：订单当前报价、报价版本、支付、最终付款截止、履约/退款任务的权威。新增独立 `cmd/worker` 消费订单任务，通过唯一内部token保护的 `ProcessOrderTask/RunDueOrderTasks` RPC调用order API所属Store；不import `package main`，不为独立consumer重构全部业务。MQ模式API只运行outbox relay、不同时运行旧任务执行循环，legacy模式保留。SQL补扫由worker触发同一RPC恢复路径。
- 订单MQ执行使用ORDER_TASK_TRANSPORT显式legacy/rocketmq选择，MQ付费状态、履约行、消息同事务；普通建单保存原CreatedAt+30min付款截止。旧DATETIME维持原driver Loc墙上时间编码与读取，新due/occurred/lease只存同instant.UnixMilli，不把格式化UTC字符串写进旧列或全局改Loc；非UTC重启补扫必须同绝对截止。mysql驱动v1.10.0对time.Time参数先In(cfg.Loc)，UTC()不等于必然8h漂移，时差缺陷以实际SQL测试证明。fulfillment增加generation/30s租约/外部effect状态，单任务按order→task短锁领取、5s外部动作、带owner/generation完成；旧消息忽略、补扫读取current generation。外部effect开始即耐久标记未知，MQ RefundPaid对未知/已尝试行暂拒绝直接void，租约过期不证明未入账，原billing ref幂等重放负责收敛。全部内部任务/隔离/恢复RPC使用唯一控制token，worker不直接写SQL。ProcessOrderTaskReq新增aggregate_id字段4且新RPC必填，worker透传envelope order_no，API锁下核对任务真实order归属；伪造aggregate返回专用TASK_ENVELOPE_MISMATCH且无业务mutation，原消息耐久隔离后才ACK，不把正确任务假标failed。确定坏原文可隔离，依赖失败不耗毒预算；requeue追加审计且不复活终态。Task4真实验证使用随机私有schema独立API/worker，不升级现有live10库。
- Task4任务RPC的task_kind固定fulfillment/deadline，失败列表与重排再区分failed_message/message_outbox，按kind单表游标分页。fulfillment保存独立execution_payload原文，包含order/item快照、tenant及原ref，不拿运输outbox的task_id/generation冒充业务原文。升级默认effect_state0不证明legacy从未尝试；generation0且空原文的pending credit/subscribe视作legacy_unknown，拒绝退款void和人工重排，自动恢复仅在order→task锁下固化既有不可变快照/稳定ref并同事务标unknown后幂等重放。failed legacy资金任务保持operator-blocked，不借补原文清零未知。新MQ任务paid事务已有快照；其他legacy空原文只在明确未执行且无租约时补一次，非空不覆盖；已有unknown且原文缺失/损坏持续阻断。failed未知effect不允许人工重置，pending未知则以已存原ref幂等自动恢复；所有重排都验证原文、订单终态及generation并追加审计，不能修改毒消息内容或编造billing查询依据。
- mall-goods：商品普通售价与库存、销售模式投影。商品类型 general/recharge/subscription 与销售模式分开，不能用 `type` 表示秒杀。
- mall-bff：用户/管理员入口与 RPC 编排，不直接执行订单 SQL。跨服务只使用生成 proto 与 HTTP 认证契约，不 import AI 域 Store。
- billing：保留资金权威，credit/refund 仍通过 billing RPC；RocketMQ仅唤醒商城动作，不迁移 billing 账务权威。
- 管理端：当前单商城复用 billing `/admin/auth/me` 的管理员会话（`agw_admin`/明确脚本 token），每次权限校验，fail-closed；控制面 token 与管理员会话不能混用。状态变更验证 Origin/CSRF 或采用显式非cookie认证。不是新增独立账号体系，不假装已有多商户归属授权。

## 8. 商品模式与库存分配

商品增加 `sale_mode`、`active_promotion_id`、`sale_mode_version`；活动增加启用时普通售价、配置版本、有效优惠截止、停止状态/停止原因与库存分配方式。每商品至多一个未停止活动，由锁商品行和条件状态更新保证，不能只做先查后插。

新活动启用对 general/限量充值从普通 `goods.stock` 划出活动数量（同SQL事务扣减并创建分配记录），防止普通/秒杀重复售卖同一物理单位；无限量充值仍记录活动限量，不伪扣其无限库存。秒杀预热库存只从该分配预算初始化。

先提交 `preparing`（普通入口暂停且秒杀未开放）、耐久初始化意图（Task5a复用mall_message_outbox NORMAL mall_seckill_orders_v2 / promotion.prepare事件，5b才relay和显式分派），再写 Redis快照/库存，最后原子发布有效模式。失败可以继续准备或耐久回滚未使用分配，不能半开放两个通道。所有销售写路径以商品行/版本为协调边界，锁顺序统一 `goods → activity → ticket/order → outbox`；不在持锁RPC中等待反向服务锁。

普通 AddCart、PatchCartQty、CreateCartOrder、CreateRechargeOrder 均在成交事务重新检查当前有效模式；旧购物车不能绕过。开启/关闭与普通结算并发时，只有一个锁下裁决结果；已生成普通单仍按自己的快照处理，不复活/改为秒杀。

截止后的有效模式读取不依赖 worker：展示/下单依据SQL截止和模式版本即时决定，worker负责持久化收口。商品列表/详情增加销售模式、活动ID、有效价格/截止字段，保留普通售价字段，避免用户猜测购买通道。

恢复普通购买只释放未占用的活动预算。增加 SQL `mall_inventory_allocations` 与 `mall_inventory_returns`：allocation 保存 total、reserved、sold、returned 及 source（finite_goods/unlimited/legacy_independent），version和created_at_ms/updated_at_ms为整数，activity_id唯一；计数上限1e6且按减法界定合计不越total。return 以 `(allocation_id, return_key, kind)` 唯一标识一次归还，kind1 close_unit/2 unused_budget、destination ordinary_goods/activity_pool/unlimited/legacy_pool，存不可变quantity/version，事务同时更新账册与普通 `goods.stock`，不只依赖 Redis restocked Set。具体列顺序/索引/check以Task5 binding schema段与权威DDL共同验证。prepare payload冻结item_type/face/bonus/普通价和config，不在消费者重读漂移；operator只审计且有效UTF8、1..128字符、无control。expectedVersion/已有活动冲突复用MALL_30003，preparing/promotion普通入口阻断复用MALL_40001，不新增未经同步的错误码。

活动仍可接受抢购时，超时单位归还活动分配并通过耐久意图幂等补入 Redis；allocation.returned只表示已经最终离开活动预算、归普通/unlimited的单位，活动期activity_pool归还不增加returned，以唯一voucher return和Redis intent防重复。停止census把尚未补Redis的activity_pool已闭单位纳入unused一次归普通，旧Redis intent随后按stop账册no-op，不同时回两个池。停止/自然截止后，未售单位和之后关闭的订单单位归回**普通 goods.stock**（finite），不再补活动 Redis；unlimited 只完成分配账册，不虚增 goods.stock；legacy_independent 继续旧来源规则，不混入有限商品库存。停止与归还用同一活动行/版本裁决，归还后不得同时放进两个池。

已有 kind=3 订单继续属于原分配，重新报价不重复扣普通库存，最终关单归还一次。停止入场、剩余预算回收、live订单等待、最终Redis清理是四个阶段；回收差异先记待核查，不能根据跨存储瞬间差值直接覆盖库存。

历史活动仍标 `legacy_independent`，不凭新规则把其库存再扣一次或归还到普通stock。迁移前阻止旧活动新入场，排空/处理旧在途单；历史清理保留旧规则与审计，不隐式转换库存来源。

## 9. 到期报价与支付安全

订单保存不可变受理快照与独立当前报价。采用 `mall_order_origins`（order_no唯一，不可变 event_id、activity/allocation ID、goods ID、普通/优惠价格、策略版本、原截止、履约快照）及 `mall_order_quotes`（order_no+quote_version唯一，price_phase、金额、有效截止、payment_deadline_at、repriced_at）。`mall_orders` 保存当前 quote_version 和当前金额；行展示价可更新，但 CreateSeckillOrder 重放只对比 origins，不再拿可变报价做创建快照比较。付款流水绑定 quote_version。报价历史只追加，不通过更新 origins 掩盖已接受价格。

新订单/消息保存普通售价和优惠截止，消费者排队跨过截止时必须直接创建原价报价；最终付款截止仍是 `effective_promotion_deadline +30min`，不是实际消费者处理时间。如果创建时已超过最终截止，记录已关闭订单/恢复意图，不返回可支付状态、不延长机会。

既有订单默认 legacy策略，不从缺失字段编造原价。迁移单元是**一个活动**：先冻结该活动入场、排空其Kafka与pending/build intent，保存活动统一的迁移普通价及 effective截止，再按有界订单批次写 origins/报价与审计，进度可重启。已付/已闭单跳过；旧15分钟扫描不得对已标记 migration_pending 的订单继续裁决，付款也返回可重试的明确迁移中状态。

管理员确认采用迁移时 `goods.price_cent` 为该活动恢复基准后才能归一化；仅凭缺字段不默认执行。无法确认的记录持续可见并阻断这些订单的支付以及该商品新活动启用，不阻断已恢复的普通购买，也不设置等待超时后自动放行。legacy_independent 库存仍保持旧来源，绝不补入普通 stock。迁移工具先只读报告，再显式提交经确认的活动批次；旧活动27等失败证据不在自动修复名单。

`GetOrder/ListOrders/BeginPayment/MarkPaid/Expire` 共用报价刷新核心；读取后可能需要提交到期转换，不能只展示过期缓存。先无锁读取不可变 origins 定位商品/活动，再按 `goods → activity → order → quote/payment/task` 获取锁，锁下重新核对 origins，禁止先持 order 锁再等 activity。普通无促销单保留订单行锁路径。超时/同步/库存归还凡同时涉及这些行也遵守同一锁序，批量只锁一个订单所需行，不跨订单RPC持锁。

管理员停止同样在 goods/activity 锁下先幂等 gate Redis、写服务端 stop_at 和 promotion_version，再提交；付款裁决持活动锁，因而看见的 stop_at 与支付顺序一致。先支付提交则保留成交价，先停止提交则按 `D=min(end_at, stop_at)` 校验；停止事务结果不确定时不重开Redis，恢复工具按耐久状态收敛。

`now >= D` 时只对 created 未付订单转换一次普通报价、增加quote_version、失效旧在途支付单。原价阶段不再因为旧延时任务或晚到的停止请求重复增加版本/延长期限；deadline task key使用(order_no,task_type,quote_version)，活动任务使用(activity_id,promotion_version)。自然到期后的手动停止即使增加操作审计也不得把D后移。

支付请求必须携带用户确认的期望报价版本/金额；BFF读到旧报价后跨截止再BeginPayment，返回价格已变的可重试409和新报价，不悄悄多扣。新报价须用户重新确认，mock也遵守。BeginPayment不得继续相信任意调用方金额，复用仅限相同provider、当前quote_version与正确金额的有效在途单。

payment_records 增加绑定报价版本及明确 `invalidated` 状态；失败单可以在同一有效版本恢复成功，但失效单不能升为paid。回调也先在同订单行锁内刷新到期报价。截止后旧低价交易即使渠道已扣款，不履约，创建按provider/trade唯一的耐久退款意图；未知交易、错额、已闭/已退后的成功扣款同样进入明确退款/人工核查策略，不能只改审计状态就假装真实退款。

Provider退款接口：`Refund(ctx, trade, amount, refundId)` 幂等；mock记录实际请求/成功事实，不涉及真人资金或付费调用。SQL退款意图提交后可ACK回调，worker执行，成功后支付流水才标refunded；失败保持可见重试。不动billing余额退款与渠道退款的职责边界。

优惠截止+30min仍未付：关闭并释放原来源库存一次；关闭/改价/支付互斥。延时消息、补扫、业务请求调用同一裁决方法，消息乱序和旧版本任务不重置报价/期限。

## 10. 耐久任务、重试与剩余问题

- 每次订单创建/付款/报价变更在同SQL事务写 `mall_message_outbox` 与 deadline task；消息ACK不是数据库权威完成状态。outbox的`delivered`仅指broker已受理，deadline的`done`仅在幂等业务处理成功后写入，两者不能混为同一状态。
- outbox同时写入权威原文`payload_raw LONGBLOB NOT NULL`及可查询`payload JSON NOT NULL`投影；MySQL JSON可能转为浮点导致高精度数值漂移，不作为Publish或重复事件payload裁决依据。原文保留首个接受payload，重放按精确JSON语义比较（键顺序/空白及等值数字表示可等价），不同精确值冲突；两个字段同事务写入，raw非法/缺失时失败可见、不回退到JSON投影。Task2尚未上线，无已部署新表数据需静默回填。精确数值比较采用有界解析：数字token≤1024字符、指数绝对值≤4096，超界首次SQL写前拒绝，避免任意big.Rat指数展开OOM；不承诺JSON投影支持所有合法JSON数值，投影写入失败必须整个事务回滚。仅新增任务表时间用BIGINT UTC Unix毫秒，不改变旧DATETIME及其本地时区读取。
- 普通订单未来DELAY落`mall_order_deadlines_v1`；远于24h的投递留SQL到窗口内。已到期的同一事件实际发布NORMAL `mall_order_work_v1`、零延时，保留SQL不可变topic/截止字段，worker根据事件类型和数据库裁决，不用过去时间假装DELAY。
- SQL任务领取采用30s租约和递增generation，动作预算5s；完成/退避条件核对owner+generation。围栏的是SQL状态，不是跨系统外部effect；消息重复及失去租约的执行仍需原业务ID幂等。普通依赖故障保留pending退避，不自动耗尽固定次数变为毒消息。
- 补扫按索引到期字段、有界keyset，调用同幂等方法；消费者暂停/重启、DLQ都不会丢失到期规则。
- 普通依赖故障指数退避但不消耗毒消息/确定性失败隔离预算；确定性业务冲突/非法payload隔离。不得自动盲目回补未知发送结果。
- 管理端/CLI提供失败列表与 `requeue`。先复核完整payload、原订单/库存来源/状态和外部幂等锚，记录operator/reason/原错误/重排次数，锁下增加执行generation，避免旧执行者覆盖新恢复。done/voided不可复活；失败库存意图既已应用只补标记，不重复加库存。
- 秒杀v2凭证改用与普通订单不同前缀 **S+14位时间戳+6位序列**，保留21字符、接受读取legacy M格式；BFF不混认非法编号，billing ref历史保持。新事件只生成S，不改普通M单号。
- v2序列按秒前缀配置 **48h TTL**，同Lua首次/刷新保留足够窗口；生成时间只允许服务器当前时间的窄窗口，拒绝历史prefix复用，防TTL后旧秒重新从1开始。legacy无TTL序列不能简单批量DEL；只在无pending/确认不再生产对应秒后按受限显式工具迁移，永久历史订单不重编号。
- 按凭证查询v2：同 ReserveLua 写 `seckill:voucher_index:<S前缀>` Hash 的 voucher→activity 字段，无固定TTL；pending仍存活时索引不能先过期。消费者SQL提交后，在同Lua比较删除pending并删除对应index字段，空Hash自然消失；安全Release/补偿同样精确删除。查询SQL ticket优先，index定位pending，index/pending完成miss后第二SQL读取覆盖交接。对账检查 orphan_index/missing_index，不自动改库存。legacy M继续有界SCAN并可按活动/买家找回；v2不依赖全局SCAN。索引类型和voucher冲突在扣库存前校验，非法索引不得造成部分写入。
- v2生成prefix来自Redis TIME，Go不传任意历史prefix；时间戳与created_ms来自同一Redis取时。每前缀序列键48hTTL；不为历史活动重投重新生成凭证，禁止恢复脚本回填过去的prefix。旧M序列键只在legacy生产通道永久停用且无pending后显式受限清理，失败时保留审计，不flushDB。
- 路由/编号/事件双版本兼容必须用测试固定；启用v2前显式处理legacy在途记录，而不是删除失败证据。

## 11. 分阶段实现与出口

这是一个跨四个服务的项目，不一次性切换全部通道。设计批准后编写详细 task-by-task 实施计划；每任务有接口、RED/GREEN断言、命令及独立审查。

| 阶段 | 可交付结果 | 完成门禁 |
|---|---|---|
| A：运输基础 | 固定SDK、私有NameServer/Broker/Proxy、NORMAL/DELAY、安全ACK适配、消息协议 | 真实发送/消费/延时/重投和fake拒绝ACK测试通过，已有模块构建不退化；未过则停止迁移 |
| B：耐久业务任务 | SQL outbox/deadline/failed inbox、单任务执行权、普通订单worker、失败重排 | 重复/崩溃/过期lease/并发终态/requeue generation测试通过，普通付款履约与超时smoke通过 |
| C：商品与报价 | 分配库存、商品模式、不可变origins、版本报价/旧单失效、渠道退款任务、管理员API | 旧购物车/双启用/支付vs停止vs改价/延迟跨截止/归还库存来源测试全部通过，管理员越权与CSRF拒绝 |
| D：秒杀迁移 | S编号/48h序列/查询索引、RocketMQ秒杀消费者、legacy排空归一化与切换 | per-topic lag边界+pending+outbox同时清零，legacy迁移报告无未确认记录才开启对应商品；真实异常恢复smoke通过 |
| E：完整交付 | 独立全分支审查、规范/接口/运行记录、私有可演示环境 | 全部指定回归actual exit0、无用例skip冒充覆盖、失败证据保留；提交/合并仍需明确授权 |

阶段D的版本化事件定义可以在A/B完成，但v2新活动入场只在C的价格/库存权威完整之后开放。Task3运输先导中，RMQ配置的API入场在Reserve前冻结，Redis无版本pending始终legacyKafka，绝不自动换投；显式transport2/policy1只用于独立owned诊断fixture验证收发→ticket/createintent→旧策略建单，policy2报价未实现前不调用旧建单/15min策略。已存在的ticket同步/超时同样先读不可变createintent校验policy，合法policy2返回not-ready，损坏或ticket身份不匹配返回可见错误，均不调用旧权威RPC或变更状态/库存；缺intent仅保留真实legacy M旧语义，不编造原价/截止，游标越过被阻挡项防止饿死后续legacy。版本字段原样保留在不可变事件/createintent；运输版本2与报价策略版本2不同，不能互相推断已ready。RMQ坏envelope用Delivery只读MessageID/Topic作为durable failed-inbox键，记录原文成功才ACK，payload内event_id不替代brokerID；receipt仍opaque。Readiness经同一已审factory的公开签名QueryRoute RPC检查显式Topic/queue/type，不以发布探针消息判断健康。这些是阶段拆分门禁，不声称业务流量已迁移。

阶段之间不询问是否继续执行已批准任务；遇破坏性操作、安全敏感新授权或不可决策的业务范围才暂停。

## 12. 验证与交付边界

TDD每个任务遵循 RED（实际预期失败）→GREEN（最小实现）→REFACTOR（回归仍绿）。配置/生成代码用契约测试验证，不能用编译错误长期代替行为RED。小步任务结束做规范与代码质量审查，缺陷修复回到失败用例；最终完整分支独立评审。

验证层级：纯逻辑时钟/fake单测、owned随机MySQL schema + miniredis、真实Redis Lua、真实RocketMQ Proxy NORMAL/DELAY收发/ACK/重投、私有完整业务smoke。源码/SDK版本核验不等于运行成功；单broker演示不冒称HA。

必测：普通旧购物车切换、同商品双启用、到期消息迟到/乱序/重复、原价恢复时旧付款单晚回调、paymentvsrepricevsclose行锁交错、排队跨截止/最终付款期限、渠道退款fail/replay、broker重启/确认丢失、失败恢复generation、编号TTL与legacy、查询索引handoff、库存分配/释放恰好一次。

现有337项相关/83项订单回归及两轮修复的证据保留，未提交工作树不会清理/覆盖。所有实验只在 `my-market-r4-verify` 所有权校验下运行；原my-market容器/卷/配置不重启，不prune，凭据不日志/不提交，不调用付费模型或真实支付。

没有提交、push、merge授权；SDD规范中的提交步骤受此约束，记录检查点而不自行提交。最终交付：代码、迁移/回退说明、接口/时序/README、真实测试与审查记录、私有可演示部署。性能验收仍单列，不伪造达标。
