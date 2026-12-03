# R4 RocketMQ 合并验收门禁

> 状态：验收模板；未执行 R4 业务验收，未授权提交或合并。

## Global Constraints

- 本文是 pre-R4 文档准备产物，不是 R4 已完成报告。文档结构 PASS 不代表 Broker、业务切换或合并 PASS。各验收项默认未验证，必须在实际交付源码及合并 SHA 上重新收集证据。合并前用候选 SHA 与未提交文件摘要记录验收，不能冒充最终 Manifest；合并后绑定实际 merge SHA 并复核证据，供后续计划消费。
- 本任务只读对照 R4 设计与计划，不读取其运行状态、不执行其 Docker/Git、不修改其文件、进程、容器、卷、Proto、SQL Schema、Compose 或 CI。以下运行步骤供后续获授权的 R4 验收执行者使用，不在本任务执行。
- 最终 Topic、Consumer Group、消息 Schema 版本、SQL 布局、Proto 字段号均 **待冻结绑定**。候选设计不是最终绑定，不从历史报告复制当前成功结论。冻结前不能开启新业务入场；冻结不预填 Manifest 实例。
- 运行验收仅在已核验所有权的私有环境、随机隔离库及相应独立服务执行。保存 owner/project/run、源码 SHA、镜像摘要、时钟、消息和任务身份、证据路径；不得使用真实支付或付费模型，不记录 token、凭据或 opaque receipt。
- SQL 业务状态是权威，MQ 受理、outbox delivered、消费组 lag、健康探针或 exit 0 都不能单独证明订单、资金或 ACK 完成。失败、SKIP、未运行、未验证必须保留，不删原文、Topic、卷、pending 或历史证据来凑通过。
- 新业务通道不双发，无自动 Kafka fallback；恢复不声称 Redis/MQ/MySQL/支付跨系统原子事务或外部 effect 恰好一次。

## Review Focus

- 秒杀 Producer/Consumer 必须沿真实命令路径使用 RocketMQ；只展示 NameServer/Broker/Proxy 启动或独立诊断收发不够。
- Broker healthy 与 Business traffic switched 独立验收；运输版本不代表报价策略 ready，源码配置不代表流量已切换。
- legacy 排空要同时检查 Kafka 分区边界、pending、建单/回补/补偿意图、未付旧单归一化，不只看 lag=0。
- ACK 必须在业务事务或耐久隔离提交后；延时仅唤醒，报价/支付/库存仍按 SQL 当前状态裁决。
- 普通订单/充值/月卡履约、到期报价与退款、库存来源、对账恢复、回退均有源代码、运行和否定路径证据。未知外部结果禁止盲目回补。

## Broker healthy

这是运输层门禁 A，不是业务切换门禁 B。

- [ ] 固定实际 Broker/Proxy/SDK 版本与镜像平台/digest，核验模块选择兼容性；记录真实配置、路由、Topic 类型与资源初始化命令。禁止依赖自动建资源；健康检查不通过发布诊断消息污染业务通道。
- [ ] NameServer/Broker/Proxy 可达、公开 SDK 连接工厂的 TLS/timeout/签名/ACK 校验接缝实际生效；生产证书校验、私有 plaintext 例外分别披露。源码检查与实际 SDK fake RPC、真实 Proxy 证据分开。
- [ ] NORMAL 发送→Receive→ACK、故意不 ACK 后重投、DELAY 不提前投递有真实结果，记录时间与身份。单 Broker/单架构证明不能外推生产 TLS、HA、AMD64 或容量已验证。
- [ ] 门禁 A 任一必测未运行/失败/跳过则阻断。即便全部通过，仍不能勾选业务切换或合并。

## Business traffic switched

这是业务层门禁 B；A 与 B 均通过、候选绑定及回退证据完整才可提交合并前验收结论，合并动作仍需授权。最终合并 Manifest 在实际 merge SHA 出现后绑定并复核，不用不存在的 merge SHA 阻断合并前检查或伪造它。

- [ ] 证明 API 真实入场→Redis 不可变预留/pending→RocketMQ Producer→独立 Consumer→SQL ticket/create intent→订单权威 RPC 的路径，不用手工 policy1 诊断 fixture 代替真实 policy2 商品流量。
- [ ] 证明普通订单付款→事务任务/outbox→RocketMQ→独立 worker→受保护 RPC→SQL 终态/外部幂等效果；SQL 补扫成功不能冒充 MQ 消费成功。
- [ ] 源码开关解析、启动布局校验、生产进程有效配置、实际路由和本 run 的消息/业务身份互相对应。最终 Topic/Group/Schema 在同一交付 SHA 冻结；若仍为待冻结绑定则本门禁保持未验证。
- [ ] 旧入场冻结与 drain-then-switch 同时满足。候选消费者、transport_version 变化、health 或旧测试报告均不是放行依据。
- [ ] 下列全部必测证据完成；任何未确认迁移记录阻断对应商品新活动，不能等待超时自动放行。未验证的非阻断部署限制须显式签收，不能静默豁免必测项。

## 秒杀 Producer/Consumer 源码与运行证据

- [ ] 源码证据记录相对路径、符号、行范围、文件摘要和候选 SHA：API 开关/Reserve 前门禁、Producer 构造与 Publish、pending relay、Consumer Receive/业务 Handler/ACK、readiness 路由。文件和函数在实际交付源码确认，不编造尚未冻结路径。
- [ ] 开关只选择唯一运输路径，非法/部分版本/未知版本失败关闭；验证旧 Kafka adapter 仅用于排空，没有双发与盲目 Release。发送已 attempt 的失败为不确定，保留原业务 event ID 幂等重放。
- [ ] 实际调用商品 API 受理，暂停 Consumer 见 queued/pending；恢复 Consumer 后同 voucher/event ID 落 ticket/create intent、同订单权威落库且不重复。消费者重启、broker 确认丢失、SQL 标记失败同样收敛。
- [ ] 新报价策略尚未 ready 时，在 Reserve 前冻结；合法 policy2 意图可见退避/not-ready，不能调用旧建单/15 分钟超时路径。运输先导与完整策略业务验收分别报告。

## 旧 Kafka 入场冻结和排空边界

旧 Kafka `seckill.orders` 是只读历史入口名称，不是新 R4 Topic 的冻结声明；不更改计费 Kafka 事件、DLQ 或其他消费者。

- [ ] 明确 drain-then-switch：先冻结旧 Producer/活动入场，记录冻结时刻、最后生产边界以及每个 partition 的末尾 offset、消费组 committed offset、lag、原始读取命令及时间。旧组提交到记录边界且 lag=0；只看全局 lag 或 outbox=0 不通过。
- [ ] 对应商品旧 pending=0、未完成建单/回补/补偿意图=0；没有发送结果未知记录。每个正常停服留下的 legacy pending/outbox 先收敛或耐久隔离并阻断对应商品，不自动改投新 MQ。
- [ ] 以活动为迁移单元：冻结、排空、只读报告、管理员确认迁移普通价与有效截止、有界归一化未付旧单及审计；已付/已闭跳过，migration_pending 不走旧支付/超时裁决。无法确认记录持续可见，不自动放行。
- [ ] 启动新入场前保存上述全量门禁证据；旧消费者只处理旧 backlog，不建设跨 MQ 桥、不删除 Kafka Topic/卷、不改计费组 offset。

## Pending/Outbox 运输版本

- [ ] Redis pending、SQL create intent 与 outbox 保存同一不可变原文和明确 transport_version、policy_version；无运输字段归 legacy Kafka，部分/未知版本拒绝，不从运输版本推断报价策略 ready。
- [ ] RocketMQ envelope 与业务 payload 的 event ID/类型/Schema/aggregate/版本/时间严格一致；非法身份不静默修正。业务幂等 ID 与 broker message ID 分工清晰，opaque receipt 不作为业务唯一性。
- [ ] SQL 事务回滚不留意图；相同 event ID 的完整原文语义重复幂等、不同精确数值冲突。Publish 使用权威 raw，不从 JSON 投影补写/漂移；缺失/损坏原文失败可见。
- [ ] delivered 只表示 Broker 受理，业务 done 只在业务提交后写入。发送前后崩溃、DB mark 失败、旧 owner 晚完成验证同 ID 收敛，不盲目回补。

## ACK/不 ACK 重投

- [ ] 业务事务/幂等结果或耐久隔离原文提交成功后才 ACK；SQL/Redis/RPC 普通依赖故障不 ACK，退避不消耗毒消息预算。混合 Receive 批次逐条分流，空批次与运输错误不混淆。
- [ ] 官方 SDK 实际连接工厂的 ACK 拒绝、非 OK、空/错身份结果必须返回错误；SDK 返回 nil 不能视为 broker 确认。ACK 失败的重投保持 SQL 幂等，不重复建单/充值/月卡/库存效果。
- [ ] 坏 envelope 以可信 broker 身份保存原始二进制，隔离提交失败不 ACK；正确业务任务不得因伪造 aggregate 被标 failed。仅认证且明确的错误分类允许隔离，不按错误字符串/泛化状态码 ACK。
- [ ] 运行证据保存本 run 发布前日志 byte offset、精确 event/task/generation/broker ID、本 run 独立 worker 的 ACK confirmed 记录及时间。旧 run、旧 offset、测试 prose、exit 0、空 Receive 都不能证明 ACK。
- [ ] 故意不 ACK→invisible 窗口后同消息重投→业务幂等→确认有实际观察记录；future DELAY 未到期仍为 pending ACK，不能宣称 drained。

## Delay

- [ ] NORMAL/DELAY 类型和实际路由分离；未来 24 小时以内才向 Broker 发 DELAY，>24 小时留 SQL 到窗口内。已到期按 NORMAL 唤醒，SQL 原截止/原文不变，不用过去时间假设延时正确。
- [ ] 真实 DELAY 记录投递时刻、最早 Receive 与实际延迟，不承诺精确业务执行时间。提前/迟到/重复/乱序消息、全 Consumer 停机跨优惠/付款截止、Broker 重启均重新读取 SQL。
- [ ] D=min(end_at,stop_at)，无停止取 end_at；优惠半开区间。最终付款截止 D+30min 固定，排队/重启/延迟不能从实际处理时间再加 30 分钟。
- [ ] 测 due-1、due 等号及最终截止边界、时区非 UTC 的旧 DATETIME 读回/重启补扫；新毫秒时间不全局改旧时区。缩时旧单 fixture 明确披露，不修改普通新单 CreatedAt+30min 的 SLA。

## 普通订单/充值/月卡履约

- [ ] 普通 cart/recharge 建单事务保存原 CreatedAt+30min 截止，paid、fulfillment task、不可变执行 payload 与 outbox 同事务提交/回滚。
- [ ] 普通订单实物、充值 credit、月卡 subscription 三条真实命令路径分别验证消息→独立 worker→唯一内部 token RPC→所属 Store→终态。说明 ship/mock、billing fake 或 owned billing 的范围，不冒充真人资金/物流。
- [ ] MQ 模式 API 仅 relay，旧执行 loop 互斥；worker 不直接写 SQL，不 import 服务 main/其他资金 Store。缺 token/重复 token、错 aggregate、未知任务/依赖失败无副作用且不假 ACK。
- [ ] claim/外部调用/finish 使用短事务、owner+generation+租约围栏；外部效果以原 ref 幂等，租约过期不证明从未执行。外部已提交但 SQL done 失败、重投/停机后恢复不重复 credit/subscribe。
- [ ] legacy_unknown、损坏执行原文、未知 effect 拒绝人工清零/void；pending unknown 用原幂等锚恢复，failed unknown 持续 operator-blocked。paid/fulfilled/refunded/closed 与 done/voided 不复活。

## 报价与支付截止

- [ ] 不可变来源与 append-only 当前报价分离；普通恢复价来自活动受理快照 goods.price_cent，不是划线价/事后商品改价。重复创建只比较 origins，不拿可变展示报价判冲突。
- [ ] D-1/D/D+30min-1/D+30min、排队跨 D 和最终截止、停止与支付/改价/关闭锁交错均验证。自然截止后晚 stop 不后移 D；已成交/终态零改价，原价恢复不重扣库存。
- [ ] Get/List/BeginPayment/MarkPaid/Expire 同裁决核心，锁等待后重新取业务时钟；用户确认版本/金额过时返回 409+新报价且必要刷新已提交，零新 trade/零 provider 调用，重新确认才能付款。
- [ ] 旧版本/错额/闭单成功扣款不履约：耐久渠道补偿与人工核查保留首原文/稳定 provider-trade/refund 锚。只有实际 adapter 成功及已核验效果后标 refunded；callback 200/pending 不表示实际退款。
- [ ] mock 真实调用记录、渠道失败/重放/外部已退但本地 mark 失败、未知 provider/manual review、不重退主交易均验证；不宣称支持真实供应商资金或新增 managed 用户主动退款。

## 库存来源与销售模式

- [ ] 同商品只一未停止活动；普通加购/数量修改/cart checkout/recharge 直购锁下重查 mode，双启用与旧购物车不能双售。preparing 先耐久意图、可信 Redis 初始化，再版本 CAS 开放；失败门保持关闭。
- [ ] finite 商品划出 allocation 预算同 SQL 事务，unlimited 不虚扣/虚增 stock；legacy_independent 不隐式转换。来源独立于报价，已受理单位转价不重复扣普通 stock。
- [ ] goods→activity→allocation→order/ticket→task/outbox 锁序在相关路径一致，RPC/外部动作不跨服务持 SQL 锁；旧活动订单按原 activity/allocation，不受新商品 pointer 误导。
- [ ] 停止入场、未占预算回收、live 单等待、最终 Redis 清理分阶段；可信 bounded census 对 pending→ticket 去重，差异 recovery_blocked，不能部分扫描后覆盖库存或 End 删除 live keys。
- [ ] 活动期回 activity_pool 与停止后回 ordinary/unlimited 的唯一 return ledger 验证；pool return→stop unused→晚 Redis restock 不双归还；paid/退款不误作 timeout 库存回补。counter/quantity/version 及分页上限行为测试有实际证据。

## 对账和恢复

- [ ] 只读对账覆盖 pending/ticket/create intent、SQL outbox/deadline/failed、allocation/return、支付/退款效果、orphan/missing voucher index；展示差异与原证据，不直接写库存。
- [ ] S 新编号与 legacy M 分开，Redis TIME 前缀/序列 48h TTL 不复用过去前缀，legacy 历史不重编号/不批量删；SQL↔pending/index handoff 二次读不假 404，wrong-type 在扣库前拒绝。
- [ ] 失败列表按 kind 单表有界 keyset；safe requeue 核对原文、原订单/库存来源/外部幂等锚、expected generation/终态，追加 operator/reason/旧新代审计。坏原文不能编辑为“成功消息”，done/voided/confirmed/manual unknown 不自动复活。
- [ ] 全队列停/重启、缺唤醒补扫、低 ID 坏项与超过一页记录验证公平/回绕；普通依赖无限退避不耗确定失败预算，SQL 写退避失败回滚可见。
- [ ] 私有探针保存 owner/run/schema/group、原 due、future deadlines、outbox_pending/outbox_failed、visible_ack proven/unknown 及 broker 原始 offset。旧失败 run 待 drain 保留；自然到期/幂等 ACK 未证实不得 DROP schema 或清 Topic/卷。
- [ ] 管理端权限每次验证，cookie 写入 Origin/CSRF 与脚本认证分离；控制 token 不替代管理员会话，无权限/错租户拒绝。恢复工具先只读报告，再获授权的精确范围操作。

## 回退入口

- [ ] Manifest 的 rollback_entrypoints 记录实际可用路径、命令、前置门禁、owner、影响范围、预期结果与证据。路径在冻结 SHA 核实，不编造一键回退脚本。
- [ ] 先停止新入场，保留 SQL 权威/原文/live recovery keys，按新 Topic/Group 的各队列边界排空或耐久隔离，核对新 pending/outbox/建单/资金/库存意图及旧单状态。新通道仍有未知结果就不重开旧通道。
- [ ] 仅改环境变量切回 Kafka 不安全；有 managed/退款 marker 而 legacy 无法解释时 fail-closed，不能把新策略降为旧 15 分钟算法。回退选择冻结版本兼容路径或停流修复，经业务核对后恢复。
- [ ] Schema/Proto 的兼容、部分迁移拒绝、数据留存与恢复步骤单列；不自动 DROP/反向 DDL、不恢复旧库存快照盖掉已发生效果，不重置已有消费组 offset。
- [ ] 隔离演练先冻结→排空→核对→单通道恢复，失败证据与未知项保留。生产回退没有授权或真实演练则报告未验证，不用 docs PASS 代替。

## 真实命令、退出码和未验证项

**当前状态：本任务仅执行离线文档测试；所有 R4 源码路径确认、运行、切换、资金、排空及回退验收均未验证。** 下表是证据合同，不是伪填的运行结果。

| 证据类别 | 命令与取证要求 | 放行规则 |
|---|---|---|
| 文档结构 | `python3 -m unittest tools.verify.tests.test_platform_plan_docs.PlatformPlanDocsTest.test_r4_gate_requires_command_path_proof -v`；`python3 -m unittest tools.verify.tests.test_platform_plan_docs -v`；`make verify-platform-plans`；记录实际 stdout/stderr、退出码 | 只验证文档/Schema 结构，不放行业务 |
| 运输 | 在冻结源码上确认 adapter/真实 Proxy 的精确命令、测试名、版本、配置/所有权及原始日志 | 不接受健康探针替代业务流量 |
| 业务/异常 | 每项实际源码路径、Go 测试/API/脚本命令、cwd/SHA、时间、输入身份、断言、退出码、日志路径/hash；分清 fake/真实 SQL/Redis/MQ | 必测失败/NOT_RUN/SKIP/UNVERIFIED 阻断 |
| 全回归 | R4 计划要求的相关全套/重点 race；`CGO_ENABLED=0 go build ./...` 由未来验收者在交付树执行；保留历史基线且新鲜复测 | 准确列 package/top/subtest/SKIP，不拿历史数量充本次通过 |
| 排空/回退 | 实际 freeze/drain/reconcile/rollback 命令与参数、分区/队列 offset 原始证据、本 run ACK/未来 due/未知 effect | exit 0 或 delivered 不证明 drained |

每次运行记录：精确命令、执行者、cwd、源码 SHA/未提交文件摘要、owner/project/run、开始结束时间、退出码（未运行用 null，不能写 0）、PASS/FAIL/NOT_RUN/UNVERIFIED、原始证据路径/hash、覆盖用例、SKIP/未验证原因。test_commands 与 test_results 一一可追溯；管道必须保存真实测试退出码，不只记日志收集器的退出码。

任意必测项缺证据保持未验证；known_limits 非空，列明生产 TLS/HA/平台/容量/真实支付等验证范围与阻断性。完全无新增限制也要明确说明已核对范围，不能空数组表示漏报。阶段先导、旧报告、fake、缩时 fixture 的覆盖与未覆盖单列。

## 冻结 Manifest

Schema 文件：[r4-freeze-manifest.schema.json](r4-freeze-manifest.schema.json)。这里只定义结构，不创建带真实值的实例；结构合法不证明证据真实、业务切换或 SHA 已合并。

| Manifest 属性 | 内容与冻结要求 |
|---|---|
| git_sha | 实际最终合并 SHA；未合并不能用候选 SHA 冒充，候选证据另记并在合并 SHA 复核 |
| schema_sha256 | 权威 SQL Schema 文件集合 SHA-256；最终 SQL 布局/列/索引值待冻结绑定 |
| proto_sha256 | 源 Proto 文件集合 SHA-256；最终字段号/消息 Schema 值待冻结绑定 |
| go_sum_sha256 | 对实际 go.sum 原始字节 SHA-256，兼容验证命令可追溯 |
| docker_image_digests | 非空镜像标识到 sha256 digest 的映射；核验实际平台及来源，不用可漂移 tag |
| kafka_topics | 非空实际保留/仅排空 Topic 清单；每个最终值待冻结绑定，计费 Kafka 不被隐式迁移 |
| rocketmq_topics | 非空实际业务 Topic 清单及类型/生产消费路由的旁证；每个最终值待冻结绑定 |
| consumer_groups | 非空实际域/Topic/进程绑定的消费组清单及旁证；每个最终值待冻结绑定，不用探针组代替生产组 |
| test_commands | 非空精确执行命令数组，参数/cwd/隔离上下文在旁证记录，不能放待执行占位命令冒充结果 |
| test_results | 非空结果对象数组：command、exit_code、status、evidence_paths、unverified；PASS 必须 exit 0，未运行 exit null，且未验证项显式说明 |
| known_limits | 非空限制数组，区分必测阻断与已签收非阻断范围，不能省略或假称全部完成 |
| rollback_entrypoints | 非空真实路径/命令和执行前提数组，freeze/drain/reconcile/restore 的旁证及授权可追溯 |

最终绑定逐项登记，不分配候选值：

| 业务用途 | Topic | Consumer Group | Schema | 绑定状态 |
|---|---|---|---|---|
| 秒杀预留、准备及活动截止 | 待冻结绑定 | 待冻结绑定 | 待冻结绑定 | 待冻结绑定；交付 SHA 实测 |
| 订单任务、订单截止与已提交事件 | 待冻结绑定 | 待冻结绑定 | 待冻结绑定 | 待冻结绑定；交付 SHA 实测 |
| 保留计费 Kafka 与 legacy 排空 | 待冻结绑定 | 待冻结绑定 | 待冻结绑定 | 待冻结绑定；不得把历史名称当新契约 |
| SQL fresh/历史升级/幂等/不兼容拒绝、Proto 生成 | 不适用；待冻结绑定 | 不适用；待冻结绑定 | 待冻结绑定 | 待冻结绑定；源码/布局/生成字节比对 |

单文件按原始字节 SHA-256；多文件 Schema/Proto 集合须在证据中列出相对路径和单文件摘要，按相对路径 UTF-8 字节序排序，以每行 `hex_sha256 + 两个空格 + 相对路径 + LF` 的 UTF-8 清单计算集合 SHA-256，拒绝重复路径或路径含 CR/LF。保存清单原文与命令供重算，不猜最终文件集合。

## 只读 R4 覆盖对照

对照源仅为控制者指定的 R4 worktree 设计与计划；候选名称/字段未复制为本清单最终值，也未从任务 checkbox 推断已完成。

| 本清单验收面 | R4 设计章节 | R4 计划任务 | 对照覆盖与边界 |
|---|---|---|---|
| 运输、ACK、Delay | §4–6、§10 | Task 1–3 | 公开 SDK 工厂/真实路由、版本原文、ACK 校验、24h/past-due、legacy drain；healthy 与 switched 分离 |
| 独立订单任务 | §7、§10 | Task 2、4a/4b | 事务任务/原文、内部认证、aggregate、租约/generation/未知 effect、旧 loop 互斥、未来消息待 drain |
| 商品报价/支付 | §8–9 | Task 5、6a/6b、7、8 | 快照普通价、固定截止、409 确认、旧 trade 补偿及管理员权限；mock 不是真实资金 |
| 库存与生命周期 | §8、§10 | Task 5a/5b、6b2b、9 | allocation 来源、pool/stop 归还、可信 bounded census、recovery_blocked/live keys、索引/编号 |
| 回退/验证/交付 | §6、§11–12 | Task 9–10 | 停流后排空/归一化、单通道恢复、新鲜回归/审查、失败证据/限制、最终冻结；当前全未执行 |

这里只确认设计覆盖面，不审查 R4 产品实现、不证明 R4 任务状态、不执行其迁移或回退。
