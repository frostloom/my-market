# 收尾后生产就绪与产品补齐证据（2026-12-22）

基线：原 worktree `main` 已同步到 `origin/main` @ `60ca7948`，本轮工作分支 `feat/post-closeout-production-readiness` 基于该提交。覆盖任务 1、3、4、5：生产 Kubernetes 验收预检与隔离备份恢复演练、秒杀 `managed-drain` 切流回滚演练、Agent 多步补偿，以及商品搜索与多品类运营视图。目标生产集群、真实生产凭据与真实生产秒杀 cohort 在部署环境执行验收。

## 1. 基线同步（任务 1）

- 原工作树在终端执行 `git -C /Users/bytedance/项目/my-market pull --ff-only origin main`，原工作树与本工作树均位于 `60ca7948`。
- 本轮全部实现位于独立分支 `feat/post-closeout-production-readiness`，Worktree 内未改动原工作树。

## 2. 生产 Kubernetes 验收（任务 3）

### 2.1 生产清单预检

- 新增 `scripts/verify-prod-manifest.py`：先调用 `scripts/verify-image-digests.sh` 检查完整 `@sha256:<64 hex>` digest，再检查占位值（`CHANGEME`、`dev-only`、`example.com/my-market`）、18 个必需应用 Deployment（`agent`、`behavior-collector`、`billing`、`commerce-core`、`commerce-edge`、`customer-web`、`gateway`、`mall-bff`、`mall-goods`、`mall-order`、`mall-seckill`、`mall-seckill-consumer`、`operations-web`、`query-api`、`reconciler`、`router`、`subagents`、`trade-service`）与可选 `mall-order-worker`、非 worker 工作负载副本数 `>=2`、`commerce-migrate` Job 镜像与 `commerce-edge` 一致、禁止本地 smoke 依赖 Deployment、`mysql-backup` CronJob／PVC 与外部 Secret 引用，以及 `my-market-internal` Issuer 与 6 张 mTLS Certificate（`trade-service`、`commerce-edge`、`commerce-core`、`mall-goods`、`mall-bff`、`mall-seckill`）。
- 新增 `scripts/test_verify_prod_manifest.py`：用完整生产 manifest 断言通过，并覆盖占位值、单副本、本地 smoke 依赖、迁移镜像不一致、缺少备份组件、缺少 mTLS 六类拒绝场景。
- 新增 `scripts/prod-k8s-acceptance.sh`：串联预检单测、`go test ./tests/chaos/... ./deploy/kustomize/... -count=1`、Python 编译检查，并支持传入渲染后的生产 manifest 或 Kustomize 目录执行清单校验。

### 2.2 隔离 MySQL 备份恢复演练

- 使用独立一次性 Docker `mysql:8.0.40` 实例（源 23317、恢复 23318），执行 `mysqldump --single-transaction --routines --triggers --databases commerce market ai_gateway` 并恢复到全新实例，演练结束后删除容器，未触碰运行中的 `my-market-r4-verify` 等实例。
- 实测：备份 0.162 s、dump 5,011 字节；恢复 0.155 s；表数一致（`ai_gateway=1`、`commerce=2`、`market=1`）；关键表行数一致（`commerce.product=3`、`market.drill_marker=2`、`ai_gateway.r4_verification_ownership=1`、`commerce.flyway_schema_history=1`）。结果已写入 `ops/observability/backup/restore-drill.md`。
- 边界：定时备份 CronJob 仍需在目标生产集群启用并执行一次调度与恢复演练；本轮为隔离数据量演练。

## 3. 秒杀 managed-drain 与切流回滚（任务 4）

- 新增 `services/mall-seckill/cmd/seckillctl/managed_drain_integration_test.go` 的 `TestManagedDrainCLIRealCohort`：通过 `storetest.New`、策略 2 `SeedManagedIntent`（S 前缀凭证 `S20261201120000000944`）与 `AcceptManagedTicket` 构造真实 cohort，调用真实 `runManagedDrainCLI` 与 `openManagedDrainConfigured` 验证：
  - ingress 开启且存在未完成 outbox／待处理票据时退出码 1、`ready=false`、计数 1/1；
  - ingress 关闭且仍有未完成项时退出码 1；
  - 完成 `seckill_outbox.status=2`、`seckill_orders.status=SeckillPaid` 后 ingress 开启仍退出码 1、`ready=false`、计数 0/0；
  - 关闭 ingress 后退出码 0、`ready=true`、计数 0/0。
- 新增 `scripts/seckill-managed-drain-drill.sh`：启动一次性隔离 MySQL（默认端口 23327）加载 `services/billing/scripts/schema.sql` 与 `scripts/r4-verification-bootstrap.sql` 后运行真实 Go 集成测试，并用 `docker compose config --format json` 断言 Compose 切流与回滚（切流：Trade consumer `true`、Go consumer replicas 0、BFF `SECKILL_ORDER_ADDR=trade-service:9091`；回滚：恢复原状态），用临时 Kustomize 目录渲染 kind overlay + `java-seckill` component 断言 Kustomize 切流（ConfigMap `true` 与 `trade-service:9091`，删除 Go consumer Deployment/HPA）与回滚（ConfigMap `false`、无目标地址、恢复 Deployment/HPA）。
- 实跑输出：`TestManagedDrainCLIRealCohort` PASS；`compose cutover/rollback assertions passed`；`kustomize cutover/rollback assertions passed`；脚本退出时清理临时容器与目录。
- 边界：目标生产集群真实业务 cohort 的 `manage-drain` 计数与切流回滚在部署环境执行；本轮在隔离 MySQL 与真实 CLI 路径完成可重复演练。

## 4. Agent 多步补偿（任务 5）

- **预览与绑定**：新增 `batch_add_to_cart`（`/a2a/commerce` 的 `commerce.batch_add_to_cart`），支持 1–5 件不同商品；预览读取当前购物车版本与原有数量，校验库存并签发绑定 batch command 的确认令牌，每项生成唯一 `operationId`；重复商品、空列表与超过 5 件直接拒绝。
- **逐项检查点与逆序补偿**：确认时逐项加入购物车并在每次状态迁移调用 checkpoint；任一执行失败或 checkpoint 失败时，逆序调用 `PATCH /api/cart/lines/{skuId}` 恢复所有已尝试步骤的原数量（原数量 0 时删除行），返回 `ErrBatchCompensated` 或 `ErrCompensationFailed`。
- **状态与台账**：`ActionRecord` 持久化 `Steps`（索引、工具、商品、SKU、数量、原数量、`operationId`、状态、错误、更新时间）与 `CompensationStatus`；状态覆盖 `pending`、`applied`、`compensating`、`compensated`、`compensation_failed`、`failed`；审计事件新增 `action.step_checkpoint`、`action.compensating`、`action.compensated`、`action.compensation_failed`；主 Agent 通过 `ActionDecisionResult.CompensationStatus` 接收子 Agent 结果并在任务快照中展示 `compensation_status`。
- **测试**：`services/agent/agent/commerce_batch_test.go` 覆盖预览快照绑定、失败逆序 PATCH 恢复（`102:0`、`101:2`）、补偿失败状态、非法输入拒绝与 HTTP reader 请求契约；`services/agent/subagents/commerce/batch_actions_test.go` 覆盖 A2A 预览／决策、失败补偿结果、台账与事件持久化及后续成功批次记录。

## 5. 商品搜索与多品类运营视图（任务 5）

- **数据模型与迁移**：新增 `V16__product_category.sql`，为 `product` 增加 `category VARCHAR(32) NOT NULL DEFAULT '精选'` 与 `(category, status)` 索引；旧迁移文件保持字节不变，已有商品自动归入 `精选`。
- **Commerce Core／Edge**：`Product`、`ProductDraftCommand`、`JdbcCatalogRepository`、`ProductApplicationService` 支持品类字段的校验（最多 32 字符、空值默认 `精选`）、创建、编辑、提交、审核与查询；`ProductController` 的创建／更新／返回体增加 `category`，并新增仅运营角色可读的 `GET /api/products/operations`，返回各品类总数及已上架／待审／草稿／退回计数与按 `category`、`status`、`q` 过滤的商品列表。
- **Trade**：`OfferReader.CatalogueEntry`、`JdbcOfferReader` 与 `CatalogController` 读取并返回商品品类；目录查询支持 `category` 参数、按品类关键词搜索与排序分页，保持 `X-Total-Count`。
- **Agent**：`CatalogQuery`、`catalogQueryArg`、`search_products` 工具 Schema、`HTTPCommerceReader` 与商城子 Agent `commerce.search_products` 全链路透传 `category`，商品格式化输出包含品类。
- **前端**：`packages/web/api-client` 增加 `ProductView.category`、目录 `category` 查询参数、`ManagedProductView`／`ProductCategorySummary`／`ProductOperationsView` 类型与 `productOperations(query)`；客户站首页增加品类筛选、查询参数与商品品类展示；商家商品页的新建／编辑／预览与列表增加品类；运营站商品页升级为多品类运营视图，展示品类汇总切换、状态／关键词筛选与商品列表，并在审核队列与代建草稿表单展示／提交品类；导航名称更新为「商品与品类」。
- **测试**：新增／更新 `CatalogPersistenceTest`、`ProductApplicationServiceTest`、`ProductControllerTest`、`ProductHttpTest`、`CatalogControllerTest`、`commerce_catalog_test.go`、`subagents/commerce/service_test.go`、`domains.spec.ts`、`HomePage.spec.ts`、`OpsProductsPage.spec.ts`。

## 6. 回归命令与结果

- `bash scripts/prod-k8s-acceptance.sh`：5 个 Python 单测通过；`go test ./tests/chaos/... ./deploy/kustomize/... -count=1` 通过；`production Kubernetes acceptance preflight passed`。
- `bash scripts/seckill-managed-drain-drill.sh`：真实 cohort 测试通过；Compose 与 Kustomize 切流／回滚断言通过。
- `./gradlew :services:commerce:commerce-core:test --tests '...ProductApplicationServiceTest' --tests '...CatalogPersistenceTest' :services:commerce:edge:test --tests '...ProductControllerTest' --tests '...ProductHttpTest' :services:commerce:trade-service:test --tests '...CatalogControllerTest' --tests '...TradeHttpFlowTest' --tests '...CouponHttpTest' --tests '...CheckoutPersistenceTest'`：`BUILD SUCCESSFUL`。
- `go test ./pkg/a2a ./services/agent/agent ./services/agent/subagents/... ./services/agent/cmd/subagents -count=1`：全部通过。
- 前端回归：`web-api-client` 7 项测试通过、`customer-web` 21 项测试通过、`operations-web` 15 项测试通过；三个包 `typecheck` 通过；`pnpm -r test`、`pnpm -r typecheck`、`pnpm -r build` 通过。

## 7. 仍需部署环境完成的边界

- **目标生产集群与真实凭据**：按 `deploy/kustomize/PRODUCTION.md` 提供不可变镜像 digest、托管数据组件、持久卷、真实 Secret、Prometheus/Grafana/Jaeger/Langfuse 与 SLO；运行 `scripts/prod-k8s-acceptance.sh <rendered-prod.yaml>` 校验渲染清单，启用 `mysql-backup` 后执行定时任务与恢复演练。
- **生产数据恢复规模**：本轮备份恢复实测为隔离 MySQL 与演练数据；生产数据量的 RTO 在目标环境按实际数据规模复测。
- **真实秒杀 cohort 切流**：在目标环境按 `docs/runbooks/commerce-cutover.md` 执行 `seckillctl managed-drain`、应用切流并完成回滚演练；本轮演练使用隔离 MySQL、真实 CLI 与渲染配置断言。
- **外部服务商与账号**：真实支付、物流、退款、S3/CDN 对象存储、真实模型上游与正式 OIDC 运营账号在部署环境按对应 Runbook 配置并验收。
- **数据库迁移**：`V16__product_category.sql` 将随目标环境 `commerce-migrate` Job 应用；执行前按生产变更流程备份并核对迁移版本。
