# 剩余生产就绪项补齐证据（2026-12-21）

基线：`main` @ `992818ec`，工作分支 `feat/remaining-production-readiness`。本轮按优先级补齐本地可落地的退款补券冻结规则、Kind 活测试 CI 入口、商品详情图片/属性契约与页面、可选订单 Worker、MySQL 定时备份组件、生产部署清单与 ClickHouse 升级 Runbook；外部服务商凭据、正式运营账号、目标生产集群与真实秒杀 cohort 在部署环境验收。

## 1. 退款补券冻结规则与 Trade 接线

- Core 优惠券台账：`CouponLedgerService` 读取优惠券模板冻结时的补偿资格并支持显式传入 `replacementAllowed`；`JdbcCouponStore` 按 `PENDING` → `ISSUED` / `NOT_ALLOWED` 记录结果，补发按 `compensation:<refundId>:<couponId>` 幂等，重放已签发补偿返回原替换券 ID，调用方不会把已签发误记为 `NOT_ALLOWED`。
- Trade 购买冻结：结算确认调用优惠券端口读取每个券的补偿规则，V21 迁移在 `checkout_coupon` 增加 `compensable` 列保存逐单快照。
- Trade 售后执行：退款成功事务内写入 `after_sale_coupon_compensation` 意图；交易后独立调用优惠券台账，原券保持 `REDEEMED`，只有冻结规则允许且订单全部订单行退款完成时才补发替换券；部分退款或规则不允许时记录 `NOT_ALLOWED`。台账或本地补券记录异常时保留 `PENDING` 意图，`SUCCEEDED` 售后状态与响应保持独立，`AfterSaleCouponCompensationSweep` 定时重试。
- 验证：`CouponLedgerTest`、`CouponPersistenceTest`、`LedgerCouponPortTest`、`CheckoutCouponTest`、`AfterSaleCouponCompensationTest`、`AfterSaleCouponCompensationPersistenceTest`、`CheckoutPersistenceTest`、`TradeMigrationsTest` 通过；手动迁移列表测试已加入 V21。
- 规则边界：按购买/售后冻结快照判断，部分退款不默认替换整张券；订单全部行退款完成且冻结规则允许才替换。

## 2. Kind 活测试 CI 入口

- 新增最小 Kustomize overlay `deploy/kustomize/overlays/kind-live`：只部署 `commerce-edge`、`trade-service`、`mysql`、`keycloak`、`mailpit` 与迁移 Job，删除无关工作负载，支付/退款使用本地 `mock` 渠道，物流保持 `none`。
- 新增 `scripts/kind-live-acceptance.sh`：创建或复用指定 Kind 集群，构建并加载 Edge/Trade 本地镜像（Edge 使用 Gradle 模块路径 `services:commerce:edge`），应用 `kind-live`，等待 MySQL/Keycloak/迁移 Job/Edge/Trade，先检查端口空闲再转发 Edge/Trade/Keycloak（默认 38091/38092/38081，可用环境变量覆盖），运行 `go test -tags e2e_local_gaps ./tests/e2e -run '^TestLocalAcceptanceGapsLive$' -count=1 -v`。
- CI 增加 `kind-live-acceptance` job；Makefile 增加 `kind-live-acceptance` 目标；`deploy/kustomize/base/kind_live_overlay_test.go` 固化最小工作负载与 mock 渠道契约。
- 验证：`bash -n scripts/kind-live-acceptance.sh`、`kubectl kustomize deploy/kustomize/overlays/kind-live`、`go test ./deploy/kustomize/...` 通过；2026-12-21 以 `EDGE_PORT=39091 TRADE_PORT=39092 KEYCLOAK_PORT=39081 make kind-live-acceptance` 在临时 Kind 集群 `my-market-live-ci` 实跑，Edge/Trade 镜像构建加载、MySQL/Keycloak/迁移 Job rollout 成功，`TestLocalAcceptanceGapsLive` 11/11 子测试通过（含商品详情 images/attributes 断言），脚本退出后已清理临时集群。实跑同时修复 Edge Gradle 模块路径 `services:commerce:edge` 并增加本地端口占用前置检查，避免命中既有端口转发栈。

## 3. 商品详情图片与属性

- Core V10 迁移为 `product` 增加 `images_json`、`attributes_json`；`ProductDetailsJson` 负责 JSON 编解码与空值兼容；`ProductDraftCommand` 校验图片最多 8 张（`http://`、`https://` 或站内 `/...`，单条最多 512 字符）与属性最多 32 项（键 1–64 字符、值最多 255 字符），并补充拒绝脚本协议、协议相对 URL、超出数量与超长键的负向测试。
- `Product`、`ProductApplicationService`、`JdbcCatalogRepository` 保存并读取图片与属性；Trade `JdbcOfferReader`、`OfferReader.CatalogueEntry`、`CatalogController.ProductView` 返回 `images` 与 `attributes`；Edge 创建草稿请求接收同名字段并在响应中返回。
- 客户站 `packages/web/api-client` 的 `ProductView` 补充字段；`ProductPage.vue` 渲染图片画廊（多图缩略图切换、无图回退占位图）与属性键值列表；新增 `ProductPage.spec.ts` 覆盖切换与属性展示。
- 本地活测试 `commerce_local_gaps_test.go` 的商品发布辅助函数创建带图片与属性的草稿，并在目录详情断言两个字段；`frontend-backend-integration-contract.md` 同步字段与页面映射。
- 验证：`CatalogPersistenceTest`、`ProductApplicationServiceTest`、`ProductControllerTest`、`ProductHttpTest`、`CatalogControllerTest`、`CheckoutPersistenceTest`、`TradeHttpFlowTest`、`TradeMigrationsTest` 通过；`pnpm --filter @my-market/customer-web test`、`typecheck` 与全工作区 `pnpm -r test`、`pnpm -r typecheck` 通过。

## 4. 可选 K8s 组件与生产化清单

- 可选订单 Worker 组件 `deploy/kustomize/components/order-worker`：切换 `mall-order` 的 `ORDER_TASK_TRANSPORT=rocketmq`，部署独立 `mall-order-worker`（2 副本、PDB、HPA、独立 ServiceAccount、NetworkPolicy、`/healthz` 探针，不读取业务库 DSN），通过 `mallmq-credentials` Secret 注入 endpoint/plaintext/access-key/secret-key，通过 `gateway-tokens` 复用控制面令牌与服务身份密钥；dev/canary 增加占位 Secret 以支持本地启用。
- 可选 MySQL 定时备份组件 `deploy/kustomize/components/mysql-backup`：每日 02:00 CronJob 使用 `mysqldump --single-transaction --routines --triggers` 备份 `commerce market ai_gateway` 到 `mysql-backup` PVC，保留 7 天；凭据从 `mysql-backup` Secret 读取；附启用与恢复说明并更新 `ops/observability/backup/restore-drill.md` 的边界。
- ClickHouse 升级 Runbook：`ops/runbooks/clickhouse-upgrade.md` 记录按序迁移、连接器配置更新、验证、回退与 RPO/RTO。
- 生产部署清单 `deploy/kustomize/PRODUCTION.md` 与镜像校验脚本 `scripts/verify-image-digests.sh`：渲染生产 overlay 后拒绝任何未带 `@sha256:` 的镜像引用。
- 验证：`go test ./deploy/... ./tests/chaos/...` 通过；`scripts/verify-image-digests.sh` 对 digest 清单通过、对可变 tag 清单与空清单拒绝；`kubectl kustomize` 渲染 dev+order-worker 与 dev+mysql-backup 通过。

## 5. 回归结果

- `./gradlew :services:commerce:commerce-core:test :services:commerce:trade-service:test :services:commerce:edge:test --console=plain`：`BUILD SUCCESSFUL`（564 个 Trade 测试通过，Core 与 Edge 通过；补充修复 `CouponHttpTest` 手动迁移清单缺少 V10 的问题）。
- `go test ./deploy/... ./tests/chaos/... -count=1`、`go vet -tags e2e_local_gaps ./tests/e2e`、`go test -tags e2e_local_gaps ./tests/e2e -run '^$' -count=1`：通过。
- `pnpm -r test`、`pnpm -r typecheck`、`pnpm --filter @my-market/customer-web build`：通过（Vitest 23 项 + Playwright 确定性浏览器 E2E 6 项；8 个 workspace typecheck 通过）。
- `python3 -m unittest discover -s scripts`：`OK`（新增 `scripts/test_verify_image_digests.py` 与 `scripts/test_kind_live_acceptance.py` 覆盖镜像 digest 校验与 Kind 活测试脚本路径契约）。
- `make verify-platform-plans`：151 项测试通过，26 份文档校验通过。

## 6. 仍需部署环境完成的边界

- **真实支付、物流、退款服务商**：在目标环境配置服务商端点、HMAC 密钥、超时与出口策略并选择 `http` 渠道；本地用 `none`/`mock`/`http` 契约测试覆盖。
- **真实 AI 模型供应商**：配置 `AGENT_LLM_API_KEY` 与真实 DeepSeek/Anthropic 上游；本地测试使用假 LLM 与本地模拟 OpenAI 上游。
- **正式运营账号**：部署环境执行 `scripts/dev/provision-operator.sh` 完成首次改密与 TOTP 注册；本地验证使用临时账号并清理。
- **真实 OIDC 浏览器凭据**：提供 `E2E_LIVE_OIDC_USERNAME` / `E2E_LIVE_OIDC_PASSWORD` 后运行 live 套件中的登录用例；本地 live 套件以临时 TOTP 运营令牌验证 3 条运营用例。
- **目标生产集群**：按 `deploy/kustomize/PRODUCTION.md` 提供不可变 digest、托管数据组件、持久卷、真实 Secret、Prometheus/Grafana/Jaeger/Langfuse 部署与 SLO 告警；启用 `mysql-backup` 后执行定时任务与恢复演练；当前 Kind 仍为单副本 smoke 依赖与 emptyDir。
- **秒杀真实 cohort**：在目标环境按 `docs/runbooks/commerce-cutover.md` 记录 `seckillctl managed-drain` 计数、切流与回滚；目标负载/性能验收按目标环境执行，本地验证限于隔离 Broker 与本地负载实验。
- **Agent 多步补偿**：当前写工具均为单步并已有无补偿拒绝路径与人工干预测试；首个真正多步写工具接入时补充补偿钩子。

## 7. 后续本地收尾

- 跨 Edge 副本消息中继与客户端轮询、媒体 S3/MinIO 适配、CI `web` 门禁/`main` 分支保护、真实 OIDC 浏览器复验与文档同步见 [剩余缺口收尾证据](remaining-gaps-closeout-2026-12-21.md)。
