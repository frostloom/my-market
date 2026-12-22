# 前端剩余缺口补齐证据（2026-12-21）

基线：分支 `feat/frontend-remaining-gaps`，基于 `main` @ `8f599140`；相关改动已合并到 `main` @ `afbfd1d7`，随后在 `verify/kind-frontend-gaps` 分支完成 Kind 多副本实栈验证与修复，并通过 PR #12 合并到 `main` @ `fb31d50e`。

## 1. 消息 WebSocket 私聊闭环

- **一次性握手票据：** Edge 新增 `MessagingTicketService` 与 `MessagingTicketController`，`POST /api/messaging/socket-ticket` 为已验证 JWT 主体签发 60 秒有效、仅可使用一次的随机票据；`SubjectHandshakeInterceptor` 从 `ticket` 查询参数消费票据并把连接绑定到对应主体，携带原始 `subjectId` 的握手被拒绝。
- **前端实时消息：** `@my-market/web-api-client` 新增 `openMessagingSocket`，先获取票据再建立 `ws://` 或 `wss://` 同源连接，解析 `{conversationId, sequence, sender, body}` 推送；客户站消息页与运营站商家消息页在挂载时连接、收到消息后刷新当前会话与列表、卸载时关闭连接。持久化历史继续作为权威数据源。
- **代理接线：** 客户站与运营站 Vite 开发代理、nginx 配置加入 `/api/messaging/socket` WebSocket Upgrade、`/api/messaging/` 普通 HTTP 与 `/api/media`（含 `/api/media/{id}`）代理，媒体请求体上限设为 4 MiB；新增 `deploy/docker/nginx/ws-proxy.conf` 并由 `web.Dockerfile` 复制进镜像；Edge 安全链允许 WebSocket 握手与媒体读取，业务接口继续要求 JWT。

## 2. 媒体上传与静态资源服务

- **核心与 Edge：** Core 迁移 `V11__media_objects.sql` 新增 `media_object` 表，`JdbcMediaRepository` 持久化 UUID、所有者、类型、大小与二进制内容。Edge `MediaController` 提供需要 JWT 的 multipart `POST /api/media`（仅接受 PNG／JPEG／WebP／GIF，单文件不超过 2 MiB，校验文件魔数，超限返回 413 `PAYLOAD_TOO_LARGE`）与公开只读 `GET /api/media/{id}`（长期缓存）。
- **业务引用：** Core 迁移 `V12__review_images.sql` 为评价增加 `images_json`；Trade 迁移 `V22__after_sale_evidence.sql` 为售后申请增加 `evidence_refs_json`；`MediaReferences` 统一校验与编解码 URL 列表（最多 8 个，支持 `http(s)` 与站内 `/...` 路径，单个不超过 512 字符）。评价提交与各查询视图输出 `images`；售后申请、买家/商家历史与运营队列输出 `evidenceRefs`。
- **页面接入：** 客户站账户页头像、订单详情页评价图片与售后凭证、商品评价展示、售后详情页凭证缩略图，以及运营站商家/平台售后列表凭证列均接入上传与展示。

## 3. 订单物流轨迹

- **后端读模型：** Trade `JdbcOrderReader` 联合履约效果读取订单行 `trackingRef`；新增 `OrderTrackingView`、`OrderTrackingReader`、`JdbcOrderTrackingReader` 与 `OrderTrackingController`，提供 `GET /api/orders/{orderId}/tracking`。接口按订单所属主体校验权限，未知订单返回 404、非本人订单返回 403，并按订单行返回履约状态、运单号与时间线（下单、支付、履约、发货、确认收货事件）。
- **前端页面：** 客户站新增 `/orders/:orderId/track` 物流轨迹页，展示每条订单行的状态、运单号与事件列表；订单详情页提供进入轨迹页的入口。

## 4. 秒杀活动创建

- **运营站表单：** `OpsSeckillPage` 新增活动创建表单，提交 `goods_id`、`expected_sale_mode_version`、`seckill_price_cent`、`quantity`、`start_at_ms`、`end_at_ms` 字段，创建成功后刷新活动与毒消息列表；API 客户端补齐 `seckillAdminActivities` 与 `createSeckillActivity`。
- **同源代理：** 运营站 Vite 与 nginx 将 `/api/seckill/admin/**` 重写并代理到 mall-bff `/api/v1/admin/seckill/**`；nginx 规则置于 Trade 秒杀路由之前，`deploy/kustomize/base/platform_workloads_test.go` 同步断言 WebSocket、媒体与秒杀运营代理配置。mall-bff 管理接口继续要求 `platform-operator` 或 `admin` 角色并拒绝服务身份；Kustomize 基础策略已允许 mall-bff 访问 Keycloak 8080，Kind 依赖策略已放行 mall-bff 抓取 JWKS，运营站网络策略已放行 mall-bff 18090。

## 5. 商家草稿商品编辑、预览与元数据

- **后端更新：** Core `ProductApplicationService.updateDraft` 校验店铺成员资格、预期版本与草稿状态后保存新版本；Edge `ProductController` 新增 `PUT /api/products/{productId}`，请求体包含 `expectedVersion`、名称、规格、AI 商品标记、权益套餐/类型、图片与属性。`ProductHttpTest` 覆盖编辑成功、非店铺成员 403 与过期版本 409。
- **运营站界面：** 商家商品页新增编辑表单（名称、规格、价格、商品类型、AI 套餐、图片上传/移除、属性键值增删）与买家侧预览面板；保存后若价格变更，继续调用价格发布接口同步新价格；API 客户端补齐 `updateProduct`。

## 6. AI 工作空间充值、兑换与订阅管理

- **Billing 权限与接口：** `WorkspaceAccess` 增加 `can_manage_billing`（仅 `OWNER` 为 true）；store 新增 `RedeemWorkspaceVoucher` 与 `CancelWorkspaceSubscription`，先校验工作空间成员与账单管理权限，再复用既有兑换与退订逻辑。Billing 管理端新增 `POST /ai/workspaces/{id}/redeem` 与 `POST /ai/workspaces/{id}/subscription/cancel`；Gateway 新增对应 `/api/ai/workspaces/:id/redeem` 与 `/subscription/cancel` 代理路由及转发测试。
- **客户站账单与购买：** 工作空间页按 `can_view_billing` 展示余额与订阅状态，按 `can_manage_billing` 提供兑换码输入与取消续费；加载 `CREDIT` 与 `SUBSCRIPTION` 类型商品，点击“购买并结算”将商品加入购物车并跳转 `/checkout?workspaceId=<id>`。结算页读取查询参数并预选对应受益工作空间。
- **测试覆盖：** `WorkspacePage.spec.ts` 增加兑换、退订与购买跳转用例，`CheckoutPage.spec.ts` 增加查询参数预选用例；Gateway、Billing 管理端与 store 测试通过。

## 7. 文档与契约同步

- 更新 [前端接入契约](../specs/frontend-backend-integration-contract.md)：补充 `can_manage_billing` 能力表、工作空间兑换/退订接口，以及媒体、消息票据、物流轨迹、评价图片、售后凭证、商品草稿更新、秒杀运营代理与工作空间购买结算联动章节。
- 更新 `README.md` 的当前定位证据入口、Review／Messaging／Governance 能力边界与浏览器前端能力说明；旧前端完成证据文档补充到本证据文档的链接。

## 8. 本地验证结果

- `pnpm -r typecheck`：通过（9 个 workspace 项目）。
- `pnpm -r --filter '!@my-market/browser-e2e' --if-present test`：50 项通过（客户站 20、运营站 12、API 客户端 7、认证 5、遥测 4、UI 2）。
- `pnpm -r --filter '!@my-market/browser-e2e' build`：客户站与运营站生产构建通过。
- `pnpm --filter @my-market/browser-e2e test`：10 条确定性 Playwright 浏览器测试全部通过。
- Gradle 完整测试：`./gradlew :services:commerce:commerce-core:test :services:commerce:trade-service:test :services:commerce:edge:test --offline --console=plain` 返回 `BUILD SUCCESSFUL`（10m36s），939 项测试通过（Core 209、Trade 568、Edge 162），0 失败，1 项既有跳过；覆盖 Edge 媒体上传/读取、WebSocket 一次性票据与拒绝原始主体、商品草稿编辑、Trade 物流轨迹权限、评价图片与售后凭证迁移、持久化与既有回归用例。
- Go 测试通过：`go test ./services/gateway/internal/handler ./services/billing/admin ./services/billing/store ./services/mall-bff ./deploy/compose ./deploy/kustomize/... -count=1` 全部通过；新增 `TestWorkspaceBillingRequiresOwnerAndRedeemsVoucher` 覆盖 `can_manage_billing`、非 OWNER 拒绝兑换/退订、OWNER 兑换与重试幂等，`TestWorkspaceErrorsAndBodyLimits` 覆盖账单拒绝的 403／404／400 映射。
- `git diff --check`：无空白错误；冻结 schema 文件保持原样。

## 9. Kind 多副本实栈验证（2026-12-21）

在 Kind 集群 `my-market-ha`（3 节点、命名空间 `my-market-smoke`、各服务 2 副本）重建并加载最新镜像，执行 Flyway 迁移（Core V10–V13、Trade V21–V22），滚动重启 commerce-core、commerce-edge、trade-service、gateway、billing、customer-web、operations-web 与 mall-bff 后完成验收。

### 9.1 验证中发现并修复的问题

1. **媒体上传代理：** 两站 nginx 原先只配置 `/api/media/`，`POST /api/media` 被 301 到内部端口；改为 `location ~ ^/api/media(/|$)` 并设置 `client_max_body_size 4m`。Edge 对超过 2 MiB 的图片新增 `MediaTooLargeException` 并映射为 413 `PAYLOAD_TOO_LARGE`。
2. **消息票据代理：** 两站 nginx 缺少 `/api/messaging/` 普通 HTTP 代理，`POST /api/messaging/socket-ticket` 返回 404；补充代理规则并保留 `/api/messaging/socket` 的 WebSocket Upgrade 规则。
3. **多副本 WebSocket 票据：** 票据原先只存于单个 Edge 进程内存，双副本轮询下首次握手命中另一副本返回 200；新增 Core 迁移 `V13__messaging_socket_tickets.sql` 与 `JdbcMessagingTicketStore`，以 SHA-256 摘要写入共享 MySQL，在行锁事务中原子消费一次。
4. **秒杀运营代理：** 运营站 nginx 与 Vite 将 `/api/seckill/admin/**` 重写为 `/api/v1/admin/**`，缺少 `/seckill` 段；同时运营站 NetworkPolicy 出站未放行 mall-bff 18090 导致请求超时。修正重写目标、Vite 代理与 `networkpolicy-web.yaml`。
5. **浏览器同源校验：** nginx `api-proxy.conf` 将上游 Host 覆写为内部服务名，导致 Gateway `BrowserSameOrigin` 拒绝客户站 `POST /api/ai/**`；改为保留浏览器 Host（`$http_host`）。mall-bff 的 Keycloak-JWT 管理路径按访问 Host 校验浏览器 Origin，脚本请求省略 Origin 继续可用，跨源 Origin 返回 403。

### 9.2 验收结果

- `TestFrontendRemainingGapsLive`（`go test -tags e2e_local_gaps ./tests/e2e -run '^TestFrontendRemainingGapsLive$'`）：5 个子用例通过，覆盖草稿商品版本与成员校验、媒体上传读取/超限 413/WebSocket 一次性握手、物流轨迹/评价图片/售后凭证、工作空间权限与兑换码幂等、秒杀运营列表/创建/停止。
- `TestLocalAcceptanceGapsLive`：11 个子用例通过。
- 内置镜像浏览器验收 `pnpm --dir apps/browser-e2e test:kind`：2 条通过，覆盖客户站工作空间账单、消息票据与物流路由，以及运营站通过 nginx 管理代理创建并停止秒杀活动。
- 回归：`./gradlew :services:commerce:edge:test --offline` 返回 `BUILD SUCCESSFUL`（含新增 `MessagingTicketStoreTest`、媒体与异常处理测试）；`go test ./services/mall-bff ./services/gateway/internal/handler ./services/billing/admin ./services/billing/store ./deploy/compose ./deploy/kustomize/...` 全部通过；`go test ./tests/chaos -run '^TestTheR4FreezeStillDescribesThisTree$'` 通过；`git diff --check` 通过。
- 提交与合并：验证分支提交 `f5b60a74` 已通过 PR #12 合并到 `main`（合并提交 `fb31d50e`）。

## 10. 剩余边界

- 真实 Keycloak 授权码登录的浏览器完整走通需要正式测试账号与密码凭据；客户站授权码 + PKCE 登录已有通过记录，最新 live 套件在未提供 `E2E_LIVE_OIDC_USERNAME` / `E2E_LIVE_OIDC_PASSWORD` 时跳过该用例，本次 Kind 验收使用临时 Keycloak 买家/人类运营令牌与内置前端镜像。
- Edge 的 WebSocket 连接表保存在单个实例内；双副本下跨实例即时推送需引入共享 Pub/Sub 或在客户端增加轮询刷新，历史消息仍以 MySQL 为权威数据源。
- 媒体对象当前存储在 MySQL `MEDIUMBLOB`，适合不超过 2 MiB 的图片；生产大流量场景可在保持 `/api/media/<id>` URL 契约的前提下切换为对象存储与 CDN。
- 秒杀活动创建在部署环境使用具备 `platform-operator` 或 `admin` 角色的 Keycloak 人类账号验收；支付、物流与退款供应商凭据在目标环境按 Runbook 配置。
- 验证修复已通过 PR #12 合并到 `main`（提交 `f5b60a74`，合并提交 `fb31d50e`）。
- 上述跨副本消息与媒体对象存储边界已在后续分支补齐，见 [剩余缺口收尾证据](remaining-gaps-closeout-2026-12-21.md)。
