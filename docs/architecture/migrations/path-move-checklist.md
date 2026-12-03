# 路径移动逐次验收清单

> 状态：PRE-R4 模板；每个路径移动必须独立填写，本次未执行移动或产品验收。

## Global Constraints

- 不触碰 R4 工作树、产品代码、Proto、Schema、Compose 或 CI；不提交、推送、合并。此清单定义未来迁移条件，不授权本次执行。
- 从 [保存矩阵](existing-assets-preservation.md) 选择具体行；每次移动记录 `current_path`、`classification`、`target_path`、`move_trigger`、`compatibility_updates`、`verification_command`。分类只允许 `retain`、`move`、`extract`、`extend`、`replace`、`new`。
- 冻结证据默认 `retain`；`eval/ai-gateway`、`docs/ai-gateway`、`deploy/langfuse` 原位保留。不得修改历史快照、基线、原文、摘要或为美化目录重写历史证据链接。
- 最终 R4 源契约、字段号、包映射、生成布局和运输绑定均待冻结绑定；只能以实际合并 SHA 的 Manifest 和真实检查结果作为输入。

## Review Focus

- 七类依赖检查是“每个移动”的要求，不是整个项目做过一次即可；无命中也要记录检索命令、范围、输出与不适用原因，不能省略类别。
- `services/agent` 的路径移动与新增商城工具分开；`libs` 在至少两个真实消费者出现前不抽取。
- Gateway 前端现有入口为 `portal.html`/`dashboard.html`，Vite 当前输出 `services/gateway/internal/web/dist`，Go 静态资源入口为 `services/gateway/internal/web/web.go`。不要依照过期注释猜路径。
- 计费 Kafka/Outbox 原位保护不放宽 R4 商城 RocketMQ 业务命令验收；普通商城 Java 替换不退役 Go 秒杀。

## Move Principles

- [ ] 路径移动与行为修改分开，采用独立变更；先记录旧路径基线，再做行为不变的 rename/import/config 更新。需要新增行为时在另一个任务/变更中评审，不用搬迁掩盖重写。
- [ ] 生成代码只由源契约再生成；禁止手改 `.pb.go`、手搬生成物充当生成或复制出第二份权威。Buf 源模块、生成配置、Go/Java 消费者 import 必须原子协调；实际生成与兼容验证均有证据。
- [ ] 旧 Go 商城只有 Java 验收通过后才移动：契约、集成、E2E、故障和回归门禁通过，普通商城入口及单一写权威已切流后，才能将 mall-bff/mall-goods/mall-order 移入 `legacy/go-commerce`；此前保留行为对照，不提前搬迁，不双写，不包含 Go 秒杀。
- [ ] 核对移动范围含源码旁测试、Agent tools/eval、内嵌资源和运行入口；重叠父子资产一次协调，不能漏掉子目录，也不能拆散 Go internal 可见性边界。
- [ ] 对当前目录执行存在性检查，对目标目录核对冲突与批准来源；目标尚未存在不等于实现就绪，缺失 current_path 必须报告并阻断。

## Per-move Updates

以下七项每个移动都必须填写命中清单、更新说明和验证结果。确认无关联的类别也必须留搜索证据与原因；不要以全局 N/A 替代。

- [ ] CI：检索 `.github/workflows/ci.yml` 的工作目录、路径过滤、测试入口、缓存和 artifact 路径；更新真实命中，保存前后命令、退出码与未验证项；无命中记录搜索范围和原因，不能删除现有门禁来获得绿灯。
- [ ] Docker：检索 `deploy/docker/go-service.Dockerfile`、`deploy/docker/mall-service.Dockerfile`、Compose 的 Context、COPY、入口和资源包含关系；后续移动中更新必要引用并记录实际构建退出码，不一次性重写所有部署。无命中同样留检索结果。
- [ ] go:embed：检索所有资源引用，协同 Vite 输出、Gateway `dist`、`portal.html`/`dashboard.html` 和静态服务路由；验证缺资源编译失败路径及旧 URL 兼容。当前真实入口是 `services/gateway/internal/web/web.go`，构建后的资源不能漏出 Docker Context。
- [ ] Buf：核对源契约、模块根、import/package、根 `buf.gen.yaml`、`pkg/proto/buf.gen.yaml` 与 Makefile 生成配置；Go/Java 只从源契约再生成并完成兼容检查，记录生成一致性和消费者构建。禁止冻结前猜字段号或包映射；无关联留检索证据。
- [ ] Import Guard：`pkg/importguard` 在迁移前同时识别旧/新路径，更新扫描根、合法契约面和公开白名单；保留每个扫描根非空断言、恶意跨域 import 哨兵与退役路径拒绝，执行守卫测试，不能放宽到任意跨服务 import。
- [ ] scripts：检索根 `scripts`、`tools`、Agent tools/eval、Web scripts 的入口、相对路径、fixture 和生成物依赖；更新每个命中，记录运行或只读检查的退出码及执行范围，旧证据读取入口保留兼容。
- [ ] documentation links：核对 README、计划、运行手册、契约索引与命令中的路径链接；新文档指向新路径并保留旧路径说明，冻结证据与历史原文不重写、不搬迁。新增索引不能改写旧运行结果或摘要，无命中也记录检查命令。

## Verification Evidence

- [ ] 每个移动记录精确命令、源码 SHA、运行前后路径、退出码、原始输出/证据路径与文件摘要；未运行的退出码记 null 并填写未验证原因，不把 dry-run、skip 或文档校验当作产品验收。
- [ ] 对移动前后运行同等源码旁单元测试、Import Guard、构建和必要 E2E；保留 `go test` 输出中的 SKIP 和依赖前提。新目标脚本必须实际存在后才能列为可执行验收入口。
- [ ] 对冻结资产保存全量路径与 SHA-256 清单，在移动后逐项对比并检查未跟踪/新增文件；`git diff --exit-code HEAD -- eval/ai-gateway docs/ai-gateway deploy/langfuse` 只能证明跟踪文件未改，不能独自证明证据完整。
- [ ] 路径移动验收不证明行为重写完成；Java 对等验收记录必须单独可追溯到候选 SHA，源码 SHA 与运行进程配置匹配，普通商城只有一个写权威。
- [ ] 自审差异：只有批准范围的路径/兼容更新，无 Proto/Schema 行为变化、无冻结证据改写、无扫描根漂移、无共享代码复制。发现问题报告并阻断，不用删除测试或门禁解决。

## Current Read-only Entry Points

- `python3 -m unittest tools.verify.tests.test_platform_plan_docs.PlatformPlanDocsTest.test_asset_matrix_covers_existing_systems -v`：矩阵覆盖与保存规则。
- `python3 -m unittest tools.verify.tests.test_platform_plan_docs -v`：文档结构与负向变异测试。
- `make verify-platform-plans`：聚合准备计划、R4 门禁/Manifest、资产矩阵和本清单；仅校验文档。
- `rg -n 'go:embed' services pkg`、`rg -n 'outDir|dist|portal|dashboard' services/gateway/web/vite.config.ts services/gateway/web/scripts services/gateway/internal/web`：核对真实静态资源位置。
- `rg -n 'working-directory|paths|COPY|context|services/' .github/workflows/ci.yml deploy/docker deploy/compose`：检查当前 CI/Docker 引用。
- `make -n proto`、`make -n proto-billing`：只展示当前生成入口，不生成或安装工具，不表示 Buf/Go/Java 兼容通过。

当前本次仅运行文档测试/聚合和只读路径检查。未运行前端构建、Go 产品测试、Buf 生成、Docker、Java 或运行态 E2E，不提供这些步骤已通过的结论。
