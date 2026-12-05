# 现有资产保存与路径迁移矩阵

> 状态：PRE-R4 文档准备；资产已核对，路径移动、功能扩展和运行验收均未执行。

## Global Constraints

- 本文是后续实施的保存契约，不是本次搬迁授权。不得修改产品代码、R4 工作树、Proto、Schema、Compose、CI；不提交、推送或合并。
- 分类值只允许 `retain`、`move`、`extract`、`extend`、`replace`、`new`；每行只使用一个值，不使用“保留并扩展”等混合值。
- 冻结证据默认 `retain`：`eval/ai-gateway`、`docs/ai-gateway` 的历史原文、快照、摘要、基线和相对路径不动；新增运行写入新证据，不覆写旧结果。`deploy/langfuse` 原位保留，其历史验证 JSON 同样不重写。
- `current_path` 是本工作树中已实际存在的仓库相对路径，不使用通配符或占位符。已核对全部 16 个必需目录及附加资产。任何当前路径缺失必须报告并阻断，不能替换成相近目录。
- `target_path` 表示后续计划的目录，不表示现在已经存在。`apps/customer-web`、`apps/operations-web`、`packages/web`、`services/ai/agent`、`contracts/proto/commerce`、`contracts/proto/ai`、`gen/go` 和 `legacy/go-commerce` 下的目标目前尚未创建；它们来自已批准目标架构，不是 R4 最终绑定。
- `retain` 为本阶段原位保护；`move` 仅搬迁、不改行为；`extract` 抽取现有职责并保持单一实现；`extend` 为原位增量能力；`replace` 必须先通过对等验收再替换；`new` 只用于真正不存在的能力。本表不把现有能力重新命名为 `new`。
- 表中 `verification_command` 是后续需运行的真实入口，不是已通过的验收记录。当前仅执行文档验证与路径存在性核对；不能把 `go test` 的跳过、编译通过或 `git diff` 无变化当作 E2E 通过。

## Review Focus

- 已验证 Langfuse/OTLP、指标、Request ID、Kafka ACK/分区、Billing Outbox/Consumer、Agent 工具与 Web Workbench 都是资产，不是重写任务。
- Kafka 客户端和计费 Kafka/Outbox 的保留，不等于允许商城继续使用 Kafka 命令路径；商城运输切换必须通过 [R4 合并门禁](R4-rocketmq-merge-gate.md)。最终运输、字段号、生成布局与行为均待冻结绑定。
- `pkg/trace` 的 Request ID 与 W3C Trace Context 不混同；可观测性新增能力在后续独立行为变更中实现。
- 前端抽取保护旧 URL、鉴权、共享代码的唯一来源、Vite 输出和 Gateway 静态托管，不能以复制目录替代抽取。
- Proto 源契约与生成物统一迁移必须原子协调；生成代码只由源契约再生成，不直接编辑生成物；最终包映射与 Go/Java 插件参数待冻结绑定。
- `services/mall-bff`、`services/mall-goods`、`services/mall-order` 在 Java 对等链路验收完成并切流前继续承担行为对照；`services/seckill` 不属于旧普通商城退役范围。

## Asset Matrix

每行六列均必填。`compatibility_updates` 中七类检查必须逐次填写实际命中和更新；无命中项必须记录搜索范围、命令、结果和不适用原因，不能写一个笼统 N/A。所有后续移动还必须逐项完成 [路径移动清单](path-move-checklist.md)。

| current_path | classification | target_path | move_trigger | compatibility_updates | verification_command |
|---|---|---|---|---|---|
| `pkg/observability` | retain | `pkg/observability` | 本阶段无移动；跨服务传播或至少两个真实消费者形成后，单独评审扩展/抽取，先保护现有 OTLP、脱敏、有界处理和 Spool 语义 | CI 保留测试路径；Docker 保留 Go 公共包构建范围；go:embed/Buf 检索影响；Import Guard 保持公共库不倒挂服务；scripts 保留观测/评测入口；documentation links 保留历史证据引用 | `go test ./pkg/observability/... -count=1` |
| `pkg/metrics` | retain | `pkg/metrics` | 无移动；Java 指标标准化在后续独立增量任务完成，不替换现有指标 | CI/Docker 保留包路径；go:embed/Buf 检索影响；Import Guard 保留规则；scripts 核对指标采集入口；documentation links 保留指标口径 | `go test ./pkg/metrics/... -count=1` |
| `pkg/trace` | retain | `pkg/trace` | 无移动；新 W3C Trace Context 与当前 Request ID 分开评审 | CI/Docker 保留依赖路径；go:embed/Buf 检索影响；Import Guard 不放宽；scripts 保留 Request ID 诊断；documentation links 澄清两类 ID | `go test ./pkg/trace/... -count=1` |
| `pkg/kafka` | retain | `pkg/kafka` | 无移动；共享运输封装须至少两个消费者及契约验收，不改变已验证 ACK/分区语义 | CI/Docker 保留客户端；go:embed/Buf 检索影响；Import Guard 保留边界；scripts 保留计费与旧排空诊断；documentation links 区分计费 Kafka 与商城运输门禁 | `go test ./pkg/kafka/... -count=1` |
| `pkg/importguard` | retain | `pkg/importguard` | 原位升级门禁应在任何目录迁移前完成；不删除或用编译成功替代守卫 | CI 保留专用门禁；Docker 核对构建扫描范围；go:embed/Buf 检索影响；Import Guard 同时识别旧/新路径、非空扫描根和恶意 import 哨兵；scripts/documentation links 更新边界说明 | `go test ./pkg/importguard/... -count=1` |
| `services/agent` | move | `services/ai/agent` | R4 合并冻结后专门路径变更；所有运行/工具/评测入口和 Import Guard 已就绪；商城工具扩展另做行为变更 | CI 更新 Agent 测试入口；Docker 更新入口和 COPY；go:embed 检索 Agent 资源；Buf 核对契约依赖；Import Guard 更新白名单与扫描根；scripts 更新 tools/eval 调用；documentation links 建新路径索引但不改旧证据 | `go test ./services/agent/... -count=1`（移动前）；`go test ./services/ai/agent/... -count=1`（移动后） |
| `services/billing/internal/outbox` | retain | `services/billing/internal/outbox` | 无移动；先提炼消息契约，不重写 Store/Relay、事务边界、重试和 DLQ 语义 | CI 保留 Relay 测试；Docker 保留 billing 上下文；go:embed/Buf 检索影响；Import Guard 维护 internal 边界；scripts 保留计费运行入口；documentation links 保留故障与账务基线 | `go test ./services/billing/internal/outbox/... -count=1` |
| `services/billing/internal/consumer` | retain | `services/billing/internal/consumer` | 无移动；计费消费幂等、事务与审计基线保留，不能借商城 MQ 切换重写 | CI 保留消费测试和集成前提；Docker 保留 billing 入口；go:embed/Buf 检索影响；Import Guard 维护边界；scripts 保留 Kafka/MySQL E2E 入口；documentation links 标明未验证/跳过原因 | `go test ./services/billing/internal/consumer/... -count=1 -v` |
| `services/gateway/web/src/portal` | extract | `apps/customer-web` | 独立前端抽取任务已批准，旧 URL/鉴权/Workbench 回归、共享库抽取和静态托管方案均已验收 | CI 更新 npm 工作目录与路径过滤；Docker 更新前端 Context/COPY；go:embed 核对 services/gateway/internal/web/dist 和 Vite 输出；Buf 检索 API 生成依赖；Import Guard 核对 Gateway 边界；scripts 更新 smoke/regression 相对路径；documentation links 更新构建入口、保留旧 URL | `npm --prefix services/gateway/web run verify`（抽取前）；`make verify-platform-plans`（文档门禁，不能替代抽取后的构建验收） |
| `services/gateway/web/src/dashboard` | extract | `apps/operations-web` | 与 Portal/共享库协同抽取，角色路由和现有运维控制台回归通过；不新增独立 analytics-web | CI 更新 npm 工作目录；Docker 更新前端 Context/COPY；go:embed 保持 dist/dashboard.html 托管与旧 URL；Buf 检索接口依赖；Import Guard 核对 Gateway 边界；scripts 更新控制台回归入口；documentation links 更新运维应用索引 | `npm --prefix services/gateway/web run verify`（抽取前）；`make verify-platform-plans`（仅文档） |
| `services/gateway/web/src/shared` | extract | `packages/web` | Portal/Dashboard 两个真实消费者同时使用同一共享实现；API、样式、组件和测试依赖已协调 | CI 更新共享库构建及两个应用验证；Docker 核对 Context/COPY；go:embed 保持最终 dist 资源可用；Buf 检索客户端生成依赖；Import Guard 核对跨域规则；scripts 更新共享代码引用和回归；documentation links 更新唯一实现索引，禁止复制 | `npm --prefix services/gateway/web run verify`（抽取前）；`make verify-platform-plans`（仅文档） |
| `deploy/langfuse` | retain | `deploy/langfuse` | 无目录移动、不重复部署；K8s 客户端配置另做任务；历史 deployment/runtime-validation JSON 原文不动 | CI/Docker 保留 compose/diagnostics/zh 路径与 Context；go:embed/Buf/Import Guard 检索无关联需留结果；scripts 保留诊断入口；documentation links 保留部署、恢复与冻结验证引用 | `git diff --exit-code HEAD -- deploy/langfuse`（只证明跟踪资产未改，不证明部署健康） |
| `eval/ai-gateway` | retain | `eval/ai-gateway` | 冻结证据默认 retain；无移动、无历史重写；新商城客服数据集单独新增并引用原基线 | CI/Docker 核对评测读取路径但不搬证据；go:embed/Buf/Import Guard 检索评测工具依赖；scripts 保留基线/快照/annotation 相对路径；documentation links 建索引，保持原文与摘要不变 | `git diff --exit-code HEAD -- eval/ai-gateway`（跟踪证据不变检查；新增/未跟踪文件另核对） |
| `proto/mall/v1` | move | `contracts/proto/commerce` | 已执行：Task 6 原子迁移把源契约移到 `contracts/proto/commerce`、生成物移到 `gen/go`，字段号与包名保留，`make proto-check` 证明再生成逐字节一致 | CI 更新 Proto 检查入口；Docker 更新源契约/生成物 COPY；go:embed 检索使用方；Buf 同时更新 proto/mall/v1/buf.yaml、buf.gen.yaml 与根 Makefile proto 输入；Import Guard 同步合法契约 import；scripts 更新生成/验证入口；documentation links 更新生成索引但保留旧契约证据 | `git diff --exit-code HEAD -- proto/mall/v1`（当前冻结保护）；`make -n proto`（当前生成入口检查；后续实际再生成与兼容命令待冻结绑定） |
| `pkg/proto/billing/v1` | move | `contracts/proto/ai` | 与商城契约和生成物统一迁移，保留 Billing 合法公开契约面，源文件与生成物不能独立手搬 | CI 更新 billing 契约验证；Docker 更新生成物引用；go:embed 检索使用方；Buf 更新 pkg/proto/buf.gen.yaml 和 proto-billing 输入（当前 pkg/proto 无 buf.yaml，不能引用不存在的模块文件）；Import Guard 更新 pkg/proto/billing/v1 合法面与恶意 import 哨兵；scripts 更新生成入口；documentation links 保留历史接口索引 | `git diff --exit-code HEAD -- pkg/proto/billing/v1`；`make -n proto-billing`（检查入口，不执行生成） |
| `services/mall-gen` | move | `gen/go` | 已执行：随 Task 6 迁到 `gen/go/commerce`，Go 包名保留 `mallv1`（proto package 仍是 `mall.v1`），旧路径由 Import Guard 拒绝 | CI 更新生成一致性和消费者构建；Docker 更新 gen/go COPY；go:embed 检索资源；Buf 配置源契约到生成目录，禁止手改 pb.go；Import Guard 更新 mall-gen/gen 合法契约边界；scripts 更新生成入口；documentation links 标明源契约权威 | `go test ./services/mall-gen/... -count=1`（当前构建）；`make -n proto`（仅检查当前配置；后续生成一致性另验收） |
| `services/agent/tools/eval` | retain | `services/agent/tools/eval` | 本阶段原位保护；随 services/agent 移动时一并修改工具入口，不作为独立评测重写任务 | CI 保留评分回归；Docker 核对工具构建范围；go:embed/Buf 检索影响；Import Guard 保留 tools 合法 import；scripts 更新 Agent 移动后的入口；documentation links 不重写 Workbench 证据 | `go test ./services/agent/tools/eval/... -count=1` |
| `tools/verify` | retain | `tools/verify` | 无移动；仅增量加入平台文档门禁，不重写既有评测器 | CI/Docker 保留工具调用路径；go:embed/Buf 检索影响；Import Guard 保留 tools 扫描面；scripts 保留入口；documentation links 补新索引而不搬旧证据 | `python3 -m unittest tools.verify.tests.test_platform_plan_docs -v` |
| `docs/ai-gateway` | retain | `docs/ai-gateway` | 冻结证据默认 retain；仅在新文档建立索引，历史说明、相对链接和 evidence 原文不动 | CI/Docker/go:embed/Buf/Import Guard 检索引用需留结果；scripts 保留历史文档取证路径；documentation links 新建索引，不批量重写历史路径 | `git diff --exit-code HEAD -- docs/ai-gateway`（跟踪资产检查，不替代摘要清单） |
| `deploy/compose` | retain | `deploy/compose` | 无移动；后续部署增量单独评审，不一次性修改所有构建上下文 | CI 核对 compose 调用；Docker 保留 Context；go:embed/Buf/Import Guard 检索影响；scripts 保留 schema/smoke 入口；documentation links 保留 README 路径 | `git diff --exit-code HEAD -- deploy/compose` |
| `deploy/docker` | retain | `deploy/docker` | 无移动；目录迁移时逐个核对 go-service/mall-service 构建上下文，不在本次改 Docker | CI 保留 Dockerfile 引用；Docker 核对 COPY services/pkg；go:embed 检查 Gateway dist 打包；Buf 检索生成物；Import Guard 保留构建门禁；scripts/documentation links 保留构建入口 | `git diff --exit-code HEAD -- deploy/docker` |
| `services/mall-bff` | move | `legacy/go-commerce/mall-bff` | 旧 Go 商城只有 Java 验收通过后才移动：契约、集成、E2E、故障、回归全通过并已切流，普通商城单一写权威已验证 | CI 保留对照测试并更新 legacy 路径；Docker 停用旧入口后更新 Context/COPY；go:embed 检索资源；Buf 保留契约对照；Import Guard 限制 legacy 生产 import；scripts 更新旧入口与对照命令；documentation links 保留退役/基线索引 | `go test ./services/mall-bff/... -count=1`（移动前对照；Java 完整验收命令待后续工程规格落实） |
| `services/mall-goods` | move | `legacy/go-commerce/mall-goods` | 旧 Go 商城只有 Java 验收通过后才移动；普通商品写权威已切流、库存来源对照已验收；不搬 R4 秒杀 | CI 更新对照测试；Docker 停用旧普通商品入口后更新 COPY；go:embed 检索资源；Buf 保留商品契约对照；Import Guard 防止 legacy 写路径被重新引入；scripts 更新商品对照入口；documentation links 保留行为证据 | `go test ./services/mall-goods/... -count=1`（移动前；不能当作 Java 验收通过） |
| `services/mall-order` | move | `legacy/go-commerce/mall-order` | 旧 Go 商城只有 Java 验收通过后才移动；订单/支付/履约/退款与故障回归已通过且已切流，禁止双写 | CI 更新订单对照测试；Docker 停用旧普通订单入口后更新 COPY；go:embed 检索资源；Buf 保留订单契约对照；Import Guard 防止 legacy 越界写入；scripts 更新订单/恢复对照入口；documentation links 保留交易历史证据 | `go test ./services/mall-order/... -count=1`（移动前；SQL/运行与 Java 验收另记原始证据） |

## Verification Boundaries

- 前端目前共用 `services/gateway/web/package.json` 的 `verify`，它会构建并写入 Gateway `dist`；本次不运行。目标应用的构建命令由抽取任务建立并实际验证后记录，不能编造尚不存在的 package 脚本。
- `pkg/metrics`、`pkg/trace`、`pkg/kafka` 当前无源码旁单元测试；相应 `go test` 至多证明构建，不证明指标口径或运输行为。保留服务调用链/E2E 证据作为后续验收条件。
- Billing Consumer 测试依赖专用 MySQL 测试库及 Kafka，缺依赖会跳过；不得把 skip 记为运行通过。本阶段不创建测试库、不启动服务。
- `make -n proto`/`make -n proto-billing` 只展示现有生成入口，不生成、不安装工具；后续必须在冻结契约上记录实际生成、兼容验证命令与退出码。
- 路径移动前后都保存源码 SHA、文件摘要与命令结果。历史证据做全量摘要对照和未跟踪/新增文件核对；`git diff --exit-code` 不能独自证明证据完整。

## References

- [批准的目标架构与资产保存原则](../../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md)
- [R4 前准备计划 Task 3](../../superpowers/plans/2026-12-01-R4前设计与验收准备.md)
- [路径移动逐次清单](path-move-checklist.md)
- [R4 合并门禁](R4-rocketmq-merge-gate.md)
