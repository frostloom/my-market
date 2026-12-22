# 剩余缺口收尾证据（2026-12-21）

基线：`origin/main` @ `fb31d50e`（PR #12 已合并），工作分支 `feat/closeout-remaining-gaps`。本轮先同步文档与 README 状态，再补齐上一轮列出的本地可落地项：跨 Edge 副本消息中继与客户端轮询兜底、CI 必过门禁、S3/MinIO 媒体对象存储适配与真实 OIDC 浏览器登录复验。外部服务商凭据、目标生产集群、正式运营账号与真实秒杀 cohort 仍按部署环境验收，清单见第 7 节。

## 1. 文档与 README 状态同步

- 更新 [前端剩余缺口补齐证据](frontend-remaining-gaps-2026-12-21.md) 基线、§9.2 与 §10：记录验证提交 `f5b60a74` 已通过 PR #12 合并到 `main`（合并提交 `fb31d50e`），并更新真实 OIDC、跨副本消息与媒体的当前状态。
- 更新 [README](../../README.md) 当前定位、前端能力、Kind 验证与 CI 门禁说明。
- 更新 [前端接入契约](../specs/frontend-backend-integration-contract.md) §8.1 与 §8.2，补充对象存储配置与跨副本消息中继/轮询契约。

## 2. 跨 Edge 副本实时消息

- 新增 Core 迁移 `V14__messaging_realtime_events.sql`，建立共享事件表 `messaging_realtime_event(id, origin_id, subject_id, payload_json, created_at_ms)`，按接收主体一行记录。
- Edge 新增 `MessagingRealtimeEventStore`、`JdbcMessagingRealtimeEventStore`、`MessagingRealtimeRelay`。`MessagingSocketHandler` 在本地推送后把每个参与主体写入共享事件表；每个副本以 250ms 调度（`market.messaging.realtime-poll-ms` 可配）轮询新事件，跳过自身 `origin_id` 并推送到本副本的在线 WebSocket，定期清理 1 小时前事件。
- MySQL 消息历史仍是权威数据源；事件写入或中继失败只影响实时推送，不阻断消息发送。客户站消息页与运营站商家消息页增加 5 秒轮询兜底，刷新会话列表与当前会话消息，并仅在序列推进时更新已读游标。
- 测试：`MessagingSocketTest.aReplicaRelaysAnEventAppendedByAnotherReplica` 证明跨副本中继且原副本不重复推送；`MessagingRealtimeEventStoreTest` 在真实 MySQL 上验证共享事件读取顺序与过期清理；客户站与运营站消息页测试覆盖轮询刷新和新序列已读。

## 3. CI 必过门禁

- `.github/workflows/ci.yml` 新增 `web` job：`pnpm install --frozen-lockfile`、`pnpm -r typecheck`、前端单元测试、两站生产构建与确定性 Playwright 套件（10 条）。
- `polyglot-build` 增加显式 R4 冻结门禁步骤 `go test ./tests/chaos -run '^TestTheR4FreezeStillDescribesThisTree$' -count=1`；其余既有 job 覆盖 Go 商城、AI 网关与脚本、部署清单契约（含 `deploy/...`、`tests/chaos/...`）、Gradle 全量测试与 Kind 活测试。
- 修复 `combinedHook` 在 CI 上被 Redis 连接握手 `HELLO` 干扰导致的偶发计数断言失败；压测 `TestNewBFFRedisClientEnablesContextTimeoutBeforeUse -count=20` 通过。
- 已通过 GitHub API 为 `main` 启用分支保护：必需检查为 `mall`、`ai-gateway`、`deploy-contracts`、`polyglot-build`、`web`、`kind-live-acceptance`，要求分支与 `main` 同步、管理员同样受保护（`enforce_admins=true`），禁止强推与删除分支；`web` 检查将在本分支工作流推送后由首个 PR 运行上报。

## 4. 媒体对象存储（S3/MinIO）

- Core 新增 `MediaBlobStore`、`S3MediaBlobStore`（path-style 请求 + AWS SigV4）与 `ObjectStorageMediaRepository`：元数据写入 MySQL `media_object`，字节写入对象存储；读取时兼容历史内联 `MEDIUMBLOB` 行。
- 新增 Core 迁移 `V15__media_object_external_storage.sql`，将 `media_object.bytes` 改为可空以支持外部存储；保留既有 `/api/media/<id>` URL 与公开只读 capability 契约。
- Edge `MediaConfiguration` 按 `market.media.storage` 选择 `jdbc`（默认）或 `s3`；S3 配置项 `market.media.s3.{endpoint,bucket,region,access-key,secret-key,prefix,timeout-seconds}` 由 `MARKET_MEDIA_*` 环境变量与 `media-s3-credentials` Secret 注入。Kustomize base、dev、canary 与 kind-live 增加默认配置和凭据占位。
- 测试：`S3MediaBlobStoreTest` 启动本地 HTTP S3 桩验证 path-style PUT/GET/DELETE、SigV4 头与内容哈希；`ObjectStorageMediaRepositoryTest` 在真实 MySQL 上验证 V11+V15 迁移、外部字节读取与历史内联行兼容；`MediaConfigurationTest` 验证 `jdbc`/`s3` 选择与未知存储快速失败。
- 目标环境切换步骤见 `deploy/kustomize/PRODUCTION.md` 第 6 节；CDN 可部署在该同源路径前，保持 `/api/media/<id>` 契约。

## 5. 真实 OIDC 授权码 + PKCE 浏览器复验

- `apps/browser-e2e/playwright.live.config.ts` 将 `E2E_LIVE_OIDC_ISSUER` 与 `E2E_LIVE_OIDC_CLIENT_ID` 传入两个 Vite 站点，使 live OIDC 用例可在自定义 issuer 端口/域名运行。
- 本轮使用临时 Keycloak 26.4.2 容器（导入 `deploy/keycloak/realm/my-market-realm.json`，`KC_HOSTNAME=http://127.0.0.1:18081`）、本地运行当前分支构建的 Edge jar（连接 Kind MySQL 端口转发）与临时买家账号实跑：
  `live/oidc-login.spec.ts` 1 passed，覆盖真实授权码 + PKCE 登录、会话 `iss`/`aud` 校验、`/api/me/context` 账户读取与地址簿新增/删除。临时 Keycloak 容器、Edge 进程与临时账号已清理。
- 部署环境的正式测试账号与密码仍由发布流水线提供 `E2E_LIVE_OIDC_USERNAME` / `E2E_LIVE_OIDC_PASSWORD` 后复跑同一用例。

## 6. 本地回归结果

- 前端：`pnpm -r typecheck` 通过；`pnpm -r --filter '!@my-market/browser-e2e' --if-present test` 52 项通过（客户站 21、运营站 13、API 客户端 7、认证 5、遥测 4、UI 2）；两站生产构建通过；`pnpm --dir apps/browser-e2e typecheck` 通过；确定性 Playwright 10/10 通过；真实 OIDC live 1/1 通过。
- Java：`./gradlew :services:commerce:commerce-core:test :services:commerce:edge:test --offline --console=plain` 返回 `BUILD SUCCESSFUL`（3m46s），包含 Flyway 全量迁移、打包迁移检查与新增媒体/消息测试。
- Go：`go test ./services/mall-bff ./deploy/... ./services/gateway/internal/handler ./services/billing/admin ./services/billing/store -count=1` 全部通过；`go test ./tests/chaos -run '^TestTheR4FreezeStillDescribesThisTree$' -count=1` 通过。
- 文档门禁：`make verify-platform-plans` 通过；`git diff --check` 通过。

## 7. 仍需部署环境完成的边界

- **真实支付、物流、退款供应商与 AI 模型供应商**：在目标环境配置服务商端点、HMAC 密钥、出口策略与 `AGENT_LLM_API_KEY` 等凭据；本地保持 `none`/`mock`/`http` 契约测试与假 LLM 覆盖。
- **正式运营账号与真实 OIDC 凭据**：部署环境执行 `scripts/dev/provision-operator.sh` 完成首次改密与 TOTP 注册，并提供 `E2E_LIVE_OIDC_USERNAME` / `E2E_LIVE_OIDC_PASSWORD` 复跑 live 登录。
- **生产 K8s 集群**：按 `deploy/kustomize/PRODUCTION.md` 提供不可变镜像 digest、托管数据组件、持久卷、真实 Secret、Prometheus/Grafana/Jaeger/Langfuse 与 SLO 告警；启用 `mysql-backup` 并完成一次备份恢复演练。
- **真实 S3/MinIO 桶与 CDN**：目标环境配置 `MARKET_MEDIA_STORAGE=s3`、桶、区域、前缀、出口策略与 `media-s3-credentials`，验证真实对象签名、跨副本读取与 CDN 缓存策略；仓库内用本地 S3 桩验证 SigV4 与持久化契约。
- **秒杀真实 cohort**：按 `docs/runbooks/commerce-cutover.md` 在目标环境记录 `seckillctl managed-drain` 计数、切流与回滚。
- **Agent 多步补偿**：当前写工具均为单步；首个真正多步写工具接入时补充补偿钩子与测试。
- **商品搜索与多品类运营视图**：作为后续产品扩展，按需求单独立项。
- **CI 首次流水线验证**：本分支推送/创建 PR 后确认 GitHub Actions 的 `web` job 实跑通过，并验证 `main` 必需检查对合并生效；本地已按同一组命令完成验证。
- 所有改动当前保留在本地分支 `feat/closeout-remaining-gaps`，提交、推送与 PR 待确认。
