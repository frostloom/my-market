# 静态桌面前端接入后端评估（2026-12-16）

> 范围：`docs/design-v2` 桌面端页面（170 屏），覆盖商城、商家中心、平台运营、AI 工作台、AI 管理、公共页面；移动端抽屉导航、触屏手势与移动断点本次不接入。
>
> 结论口径：基于当前 `frontend-integration` 分支（`534dcdb4`）的服务实现、Compose 编排与设计样稿逐项核对。

## 1. 结论摘要

1. `docs/design-v2` 当前是离线视觉样稿：170 屏全部由本地 JS 模板和静态演示数据渲染，页面中的 `fetch`、WebSocket、鉴权提交均未接通。接入工作从零建立 API 客户端、OIDC 会话与页面数据状态。
2. 普通商城主链路已有可复用后端：Java `trade-service` 提供商品、购物车、结算、支付、订单、售后、评价、优惠券、履约队列与秒杀运营；Java `commerce-edge` 提供入驻、店铺成员、商品管理、会话、举报与工作空间映射。
3. 三个硬阻塞需要先处理：
   - 统一身份：商城/商家/运营走 Keycloak JWT，AI 工作台、AI 管理、秒杀买家与 AI 客服仍走 Billing/Gateway 的 `agw_user`/`agw_admin` 旧会话与租户号；桌面端一套登录入口需要把两类身份接口统一。
   - 目录读模型：`GET /api/catalog/products` 目前只返回 `productId、skuId、shopId、name、priceCents` 五个字段，且要求登录；首页、栏目、搜索、筛选、店铺页、商品详情需要的图片、规格、库存、分类、店铺信息、评价聚合、推荐位均需补齐读接口或读模型。
   - 工作空间模型：设计中的“多种工作空间、成员角色、充值/订阅授权、结算前选择受益空间”对应 Billing 多成员工作空间能力；当前 Billing 仍是“租户 + 单 portal 用户”模型，Commerce 侧 `ai_workspace_membership` 只支持写入默认映射，结算只读取默认工作空间。
4. 推荐形态：按仓库既定前端标准建立两个桌面应用，共享认证与 API 客户端：
   - `apps/customer-web`：商城 61 屏 + AI 工作台 26 屏 + 公共认证/错误页。
   - `apps/operations-web`：商家中心 23 屏 + 平台运营 26 屏 + AI 管理 26 屏 + 公共状态页。
   - `packages/web/{ui,api-client,auth,telemetry,test-utils}` 承载共享样式、模板工具、请求封装、OIDC、埋点与测试桩。
   - 首期沿用 `docs/design-v2` 的 CSS 与模板函数，通过 Vite 打包为桌面端应用，逐页把演示数据替换为 API 数据；`docs/design-v2` 保留为视觉基准，避免在文档目录内维护生产路由和构建链路。

## 2. 桌面端边界与页面归属

桌面端基线：主内容区使用顶栏（商城）或 225px 左侧栏（工作台/后台），详情页双栏展示；桌面布局保留 `docs/design-v2` 的 14px 正文、13px 辅助文字与 1280/1440 视觉基准。本次实现桌面路由、桌面侧栏与桌面交互，跳过 `@media (max-width: 900px)` 以下的移动抽屉、触屏滑动和移动端网格重排。

| 应用 | 角色 | 屏数 | 页面分组 |
|---|---|---:|---|
| customer-web | 商城 | 61 | 浏览、商品、秒杀、购物车、结算、支付、订单、售后、个人中心、收藏、地址、优惠券、评价、消息、AI 客服 |
| customer-web | AI 工作台 | 26 | 工作空间概览、模型目录/详情、对话、API Key、余额与兑换、月卡、用量、调用记录、流水、工作空间与成员、客服执行记录 |
| customer-web + operations-web | 公共页面 | 8 | 登录、选择入口、登录过期、无权访问、404、503、加载中、表单与反馈状态 |
| operations-web | 商家中心 | 23 | 入驻、店铺、成员、经营概览、商品、价格、库存、店铺订单、发货、售后、店铺评价、买家消息 |
| operations-web | 平台运营 | 26 | 经营分析、指标查询、商家审核、商品审核、栏目编排、秒杀运营、优惠券运营、评价审核、举报治理、售后仲裁、履约队列 |
| operations-web | AI 管理 | 26 | 网关总览、销售、账单、兑换码、套餐管理、订阅入账、模型定价、渠道与熔断、对账、客服审计、运营助手、AI 客服配置、接口调试 |

## 3. 后端入口与身份现状

### 3.1 当前服务入口

| 入口 | 本地地址 | 职责 | 身份方式 |
|---|---:|---|---|
| Keycloak | `127.0.0.1:8080` | OIDC 登录、PKCE、MFA、JWKS | 授权码 + PKCE（公开客户端 `commerce-edge`）；角色 `customer`、`merchant-user`、`platform-operator`、`admin` |
| `commerce-edge` | `18091` | 入驻、店铺、成员、商品管理、工作空间映射、会话、举报 | Java JWT Bearer，校验 issuer、audience=`my-market-api` |
| `trade-service` | `18092` | 目录、购物车、结算、支付、订单、售后、评价、优惠券、履约、秒杀运营 | Java JWT Bearer，同上；支付回调走签名校验 |
| `gateway` | `18080` | AI 推理 `/v1/*`、`/portal/*`、`/admin/*`、管理端与用户会话代理 | API Key、`agw_user`/`agw_admin` HttpOnly Cookie、`X-Admin-Token` |
| `mall-bff` | `18090` | 秒杀买家接口、部分旧商城/管理接口 | 旧会话 token（经 gateway `/auth/me` 校验）；普通商城接口在 `COMMERCE_ENTRY=java` 时返回 503 |
| `billing admin` | `9103` | 余额、账单、套餐、兑换码、渠道、对账、审计、客服配置 | 内部控制面令牌 `X-Control-Token`，由 gateway 以机器身份转发 |
| `agent` | `9105` | AI 客服对话、工具调用、确认预览、审计 | 租户 API Key；管理面板经 gateway 注入内部密钥头 |
| `query-api` | `18120` | 14 个已审核指标只读查询 | 当前 HTTP 入口未挂用户鉴权 |
| `behavior-collector` | `18110` | 浏览器行为事件批量采集 | Keycloak JWT Bearer，事件必须绑定已验证主体并携带 consent |

### 3.2 接入时统一处理的四件事

1. **浏览器与 Keycloak 使用同一个可访问 issuer。** Compose 当前把 `KC_HOSTNAME` 固定为 `http://keycloak:8080`，容器内服务验签正常，宿主浏览器无法解析 `keycloak` 主机名；`deploy/keycloak/compose.yml` 的 `127.0.0.1:8080` 又与栈内服务 issuer 不一致。接入前端时把 issuer 改为浏览器和所有资源服务一致可达的外部地址（本地可用 hosts/反向代理映射，测试环境用统一外部域名），同步更新 realm 的 redirect URI、web origin、post logout 地址和服务端 `MARKET_OIDC_ISSUER`。
2. **登录页改为跳转 Keycloak 授权码 + PKCE。** `signin` 屏保留视觉封面与身份提示，提交动作发起 OIDC 跳转；realm 公开客户端已禁用密码直连和隐式流。回调后把 access token 注入 API 请求，刷新失败或接口返回 401 时回到 `timeout` 状态并重新登录。
3. **前端统一同源 API 入口。** 浏览器只访问一个前端站点与同源代理路径，避免跨域 Cookie、CORS 和多套地址配置：
   - `/api/edge/*` → `commerce-edge`（入驻、成员、商品管理、会话、举报、工作空间映射）
   - `/api/trade/*` → `trade-service`（目录、交易、售后、评价、优惠券、履约、秒杀运营）
   - `/api/ai/*` → `gateway`（推理、工作台、管理端）
   - `/api/analytics/*` → `query-api`（经鉴权网关）
   - `/api/events` → `behavior-collector`
   - `/api/seckill/*` → `mall-bff`（买家秒杀）
   开发环境由 Vite proxy 转发，测试/部署环境由统一反向代理转发。注意 edge 与 trade 共享 `/api/shops/{shopId}/...`、`/api/me/...` 前缀，代理规则按完整资源后缀拆分，或在网关层统一定义对外路径。
4. **统一错误、金额与版本约定。** Java 错误体为 `{error:{code,message}}`，Go gateway/billing 多为 `{error:"..."}`，旧 BFF 使用 `{code,message}`；`api-client` 统一归一为 `{status, code, message, retriable}`。Java 金额字段以分为单位，Billing 的 `balance_cent`、`amount` 等也按分处理；前端统一整数分运算并格式化为元。写操作需要的 `operationId`、`clientMessageId`、`expectedVersion`、`previewHash` 在页面内显式保存，重试复用原幂等键，409 版本冲突重新加载当前对象。

## 4. 页面模块到后端接口映射

### 4.1 公共页面与认证

| 页面 | 接入方式 | 现状与缺口 |
|---|---|---|
| `signin`、`choose`、`timeout`、`forbidden`、`notFound`、`error`、`loading`、`feedbackStates` | Keycloak OIDC PKCE + 前端路由守卫 + 统一错误/加载组件 | 需要新增 `/api/me/context` 或在登录后组合查询店铺、工作空间与角色，决定 `choose` 页可进入的入口；当前没有统一“我的上下文”聚合接口 |

### 4.2 商城浏览与商品

| 页面 | 现有后端接口 | 接入动作与缺口 |
|---|---|---|
| `home`、`catalog`、`filter`、`category`、`search`、`noHits`、`shop`、`product`、`ratings`、`spec`、`digital`、`credit`、`membership` | `GET /api/catalog/products`；`GET /api/shops/{shopId}/reviews`；`GET /api/me/coupons`；秒杀买家 `GET /api/v1/seckill/activities` | 列表只返回 5 个字段；缺少商品详情、分类/栏目、搜索筛选排序、分页、店铺公开信息、商品媒体/规格/库存、评价聚合与评分分布；首页栏目与推荐位没有后端模型；当前接口统一要求登录，`先逛逛商城` 需要补充公开只读接口或前端先登录 |

### 4.3 购物车、结算、支付与订单

| 页面 | 现有后端接口 | 接入动作与缺口 |
|---|---|---|
| `cart`、`empty`、`checkout`、`changed`、`denied`、`payment`、`flashPay`、`paying`、`failed`、`paid`、`flashDone` | `GET /api/cart`、`POST /api/cart/lines`、`PATCH/DELETE /api/cart/lines/{skuId}`；`POST /api/checkout/preview`；`POST /api/checkout/confirm`；`POST /api/payments/checkouts/{checkoutId}/begin` | 结算预览可带 `couponIds` 并拆店铺子订单；`POST /api/checkout` 一次性下单入口不带优惠券，前端按“预览 → 确认”两段调用 |缺少地址簿与收货地址读写，订单也不保存收货地址；运费固定按 8 元收取，纯 AI 数字订单同样计入运费，与样稿“免运费”不一致；结算只使用买家默认工作空间，样稿中的“切换受益工作空间”需要后端支持按请求选择已授权工作空间；`begin` 返回支付渠道指令，当前 Compose 默认 `COMMERCE_PAYMENT_CHANNEL=none`，返回空指令且没有本地模拟回调入口，需要配置 `mock`/`http` 渠道或提供本地支付模拟回调 |
| `orders`、`order`、`digitalOrder`、`pending`、`singlePay`、`cancel`、`track`、`receive`、`delivered` | `GET /api/orders`、`GET /api/orders/{id}`、`POST /api/orders/{id}/cancel`、`POST /api/orders/{id}/lines/{lineId}/delivery`；订单行含 `fulfilmentState` | 订单详情缺少商家子订单明细、收货地址、物流单号查询、物流轨迹、售后概览；`track` 页面需要新增物流读接口；数字订单发放编号/到账时间需从 Billing 账本或履约记录补充读模型 |
| `returns`、`refund`、`refundProgress`、`refunded` | `POST /api/orders/lines/{lineId}/after-sales`、`GET /api/me/after-sales`、`GET /api/me/after-sales/{requestId}`；商家/平台对应 `decision`、`refund`、`/api/after-sales/queue` | 申请只接收数量与原因，金额由服务端按行实付分摊计算，样稿中的可编辑申请金额改为展示只读金额；凭证上传与附件字段需补充；售后状态时间线缺少独立读接口，可从详情与审计记录拼装 |

### 4.4 个人中心、评价、消息与 AI 客服

| 页面 | 现有后端接口 | 接入动作与缺口 |
|---|---|---|
| `me`、`saved`、`addresses`、`addressEdit` | 无个人资料、收藏、地址接口 | 需要新增用户资料、收藏与地址簿 API；当前商城没有收货地址持久化模型 |
| `coupons`、`claimed` | `GET /api/me/coupons`、`POST /api/me/coupons/{templateId}/claim` | 接口返回券标题、状态、优惠金额与是否可领；门槛、有效期、适用范围与过期券分栏需要扩展返回字段 |
| `reviews`、`write`、`removeReview`、`ratings`、`spec` | `POST /api/orders/{orderId}/lines/{lineId}/reviews`、`GET /api/me/reviews`、`DELETE /api/reviews/{reviewId}`、`GET /api/shops/{shopId}/reviews` | 提交接口只支持评分与文本；实拍图片、标签、匿名、草稿、有帮助计数、作者/规格/店铺信息需要扩展模型与读接口 |
| `messages`、`newChat`、`block`、`blocked` | `GET/POST /api/conversations`、`GET/POST /api/conversations/{id}/messages`、`block`/`unblock`/`close`/`read`、WebSocket `/api/messaging/socket` | HTTP 历史与发送链路齐全；WebSocket 握手需要携带已验证 JWT，浏览器需通过同源代理或握手前注入 Cookie/凭据；会话列表缺少店铺名、最后消息与未读聚合；附件目前仅接受引用字符串，需补上传存储 |
| `reports`、`report`、`reportDetail`、`appeal` | `POST /api/reports`、`GET /api/reports/me`、`GET /api/reports/{id}/timeline`、`POST /api/reports/{id}/appeal` | 举报提交需带 `targetType、targetId、shopId、reason、contentVersion、operationId`；证据仅保存引用，运营查看证据内容需要补充取证读取接口 |
| `assistant`、`confirmAI`、`expired` | `POST /portal/chat` → agent `/chat`；响应含 `reply、trace、pending_confirm、pending_preview、pending_tool` | 当前入口要求 `agw_user` 会话或 API Key；给纯 Keycloak 买家使用需要新增 Keycloak 鉴权的聊天入口并透传 `X-Buyer-Authorization`；确认流程通过下一条消息发送“确认/取消”完成，前端还需保存确认期限并处理过期重新预览 |

### 4.5 商家中心

| 页面 | 现有后端接口 | 接入动作与缺口 |
|---|---|---|
| `join`、`reviewing`、`rejected` | `POST /api/merchants/applications`、`GET /api/merchants/applications/mine` | 申请字段只有店铺名与联系电话；主营栏目、所在地、店铺介绍、预览信息需扩展表结构与接口 |
| `shops`、`members`、`invite`、`remove` | `GET /api/me/shops`、`GET/POST /api/shops/{shopId}/members`、`DELETE /api/shops/{shopId}/members/{subjectId}` | 成员列表只返回 `subjectId、role`；邀请需要账号目录查询接口；角色目前为 `OWNER、STAFF`，样稿中的细粒度店铺角色与加入时间/状态需扩展或映射 |
| `merchant` | 可由店铺订单、售后、评价、库存聚合 | 缺少经营概览、趋势、排行、待办统计接口；需要新增商家经营读接口或按店铺范围扩展分析查询 |
| `products`、`edit`、`editAI`、`preview`、`price` | `GET/POST /api/products`、`POST /api/products/{id}/submit`、`POST /api/products/{id}/review`、`POST /api/products/prices` | 支持创建草稿、提交审核、发布新价格与平台审核；缺少商品编辑、下架、删除、规格/SKU 多规格、库存调整与流水、数字权益套餐关联配置接口；列表字段只有名称、价格、状态、版本 |
| `stock`、`movements` | 无公开库存读写接口 | 需新增商家库存查询与流水接口；库存扣减/释放目前由交易内部维护 |
| `shopOrders`、`shopOrder`、`ship`、`service`、`decision` | `GET /api/shops/{shopId}/orders`、`GET .../{orderId}`、`POST .../lines/{lineId}/ship`、`GET /api/shops/{shopId}/after-sales`、`POST /api/after-sales/{id}/decision` | 订单行含履约状态与版本，可直接驱动发货；缺少买家联系方式、物流轨迹与售后申请证据；发货需 `trackingRef` 与 `expectedVersion` |
| `feedback`、`reply`、`inbox` | `GET /api/shops/{shopId}/reviews/queue`、`POST /api/reviews/{reviewId}/reply`；会话接口 | 评价回复需 `expectedVersion`；商家消息会话语义可复用 edge 会话接口，需要补充店铺侧查询/筛选 |

### 4.6 平台运营

| 页面 | 现有后端接口 | 接入动作与缺口 |
|---|---|---|
| `analytics`、`metrics` | `GET /v1/metrics/{metric}?from=&to=&dimensions=` | 14 个指标与样稿指标名一一对应；当前响应只有标量值或分组值，缺少按日时间序列、`sample_count`、数据质量（暂定/稳定）、渠道维度与指标定义元数据；HTTP 入口需增加网关鉴权并限制运营角色；商家维度需确认 `shop_id` 维度的数据范围 |
| `applications`、`onBehalf`、`approve` | `GET /api/merchants/applications`、`POST /on-behalf`、`approve`、`reject` | 运营角色校验齐全；页面需要的审核清单、店铺介绍与流转记录需扩展申请字段与审计读接口 |
| `opsShop`、`moderateProducts`、`productCheck` | `POST /api/products/{id}/review` | 平台审核通过/退回已实现；缺少“待审核商品队列”和“运营代建商品草稿”接口；代建请求仍按店铺成员校验，运营账号需要单独授权或新增代办命令 |
| `columns`、`column` | 无 | 商品栏目、首页编排、关联商品需要新增内容/栏目模型与管理接口 |
| `campaigns`、`newFlash`、`reservations`、`closeFlash`、`poison` | Java `GET /api/seckill/campaigns`、`/reservations`、`/poison`、`POST /campaigns/{id}/close`；Go BFF `/api/v1/admin/seckill/activities` | 查询与关闭、异常消息已有；活动创建在 Go BFF 管理端，使用旧的 `agw_admin` 会话与 CSRF；接入统一 Keycloak 运营身份需要给该管理组增加 JWT 管理员校验 |
| `marketing`、`couponNew`、`couponLog` | 仅买家券接口 | 缺少运营券模板新建、状态查询、券实例流水接口 |
| `moderation` | `GET /api/reviews/queue`、`POST /api/reviews/{id}/moderation` | 平台角色校验与通过/驳回/隐藏已实现；待审核队列字段可映射，缺少图片证据与操作记录展示 |
| `govern`、`caseFile` | `GET /api/reports/queue`、`claim`、`action`、`reject`、`close`、`timeline` | 流程完整；缺少按举报引用读取原始消息/评价证据的运营接口，证据内容需要补充取证服务 |
| `disputes`、`payback` | `GET /api/after-sales/queue`、`POST /api/after-sales/{id}/refund` | 运营可读队列并执行退款；`decision` 接口属于商家决策，运营页面的跳转需按角色改为只读或仅展示商家处理结果 |
| `fulfill`、`retry`、`unknown` | `GET /api/fulfillment/queue`、`GET /api/fulfillment/{id}`、`POST /api/fulfillment/{id}/retry` | 队列、重试与幂等版本齐全；未知结果核查页可展示 `UnitView` 状态与错误，跨 Billing 的入账核对需要补充查询接口 |

### 4.7 AI 工作台

| 页面 | 现有后端接口 | 接入动作与缺口 |
|---|---|---|
| `ai`、`usage`、`requests`、`ledger`、`balanceLog`、`walletRefund` | `/portal/me`、`/portal/consumption`、`/portal/topups`、`/portal/recharge-orders`、`/portal/recharge/refund` | 接口返回近 7 天消费、按模型消耗、入账流水与充值订单；缺少调用明细（请求级列表、耗时、状态）、按日用量明细与余额变动前后字段；`/portal/me` 需要绑定工作空间而非仅租户号 |
| `models`、`model`、`console`、`newSession`、`settings` | `/portal/models`；`/v1/chat/completions`（SSE）或 `/portal/completions` | 模型目录与推理链路存在；浏览器对话需要 Keycloak 会话换取工作空间计费上下文，或先创建工作空间 API Key；模型详情字段（上下文、流式、定价）按 `/portal/models` 现有字段映射，缺项由 Billing 模型表补充 |
| `access`、`keys`、`keyNew`、`keyDone`、`revoke` | `/portal/access`、`/portal/api-keys`（GET/POST/status/delete） | 密钥创建与撤销齐全，完整密钥只在创建响应返回一次；当前鉴权走 `agw_user`/API Key，需要补 Keycloak 身份到工作空间的授权桥接 |
| `wallet`、`recharge`、`redeem`、`plans`、`renew`、`credit`、`membership` | `/portal/plans`、`/portal/redeem`、`/portal/cancel-subscription`；商城数字商品与结算接口 | 充值/月卡购买走商城结算并生成履约任务；旧 `/portal/recharge`、`/portal/subscribe`、`/portal/change-plan` 当前返回 403；自动续费关闭已有接口；套餐购买、退款与权益到账需要结合订单与 Billing 订阅状态展示 |
| `workspace`、`wsCreate`、`wsMembers`、`wsAuth` | edge `POST /api/me/workspaces`（仅新增映射） | 缺少工作空间创建/列表/切换、成员与角色管理、授权开关接口；Billing 当前无多成员工作空间表；需要把 `subject_id、workspace_id、角色` 作为 Billing 权威关系建模，并在 edge 侧改为校验 Billing 关系后写入映射 |
| `history` | agent `/chat` 响应返回 trace；Billing `/admin/audit` 仅管理端 | 缺少工作空间/用户维度的客服执行历史查询接口 |

### 4.8 AI 管理

| 页面 | 现有后端接口 | 接入动作与缺口 |
|---|---|---|
| `overview`、`sales`、`bills`、`billDetail`、`providers` | gateway `/admin/overview`、`/admin/sales`、`/admin/bills`、`/admin/providers`、`/admin/health` | 总览、销售、账单列表、熔断提供方已有；缺少单请求结算过程详情、按时间段分桶趋势与租户维度汇总；管理接口当前校验 `agw_admin` 会话，需要接入 Keycloak `platform-operator`/`admin` 角色（MFA 由 Keycloak 流程保证） |
| `vouchers`、`generate`、`codes` | `/admin/vouchers` GET/POST | 可用；完整兑换码仅在生成响应返回，需在页面内一次展示并提示保存 |
| `planManage`、`planNew`、`stopPlan`、`subscription` | `/admin/plans` GET/POST、`/admin/subscription`、`/admin/topups` | 套餐列表与保存已有；缺少停用/版本化/复制语义与“停用保留历史订阅”的显式字段；订阅入账可查询租户订阅与余额，账本流水需组合 `/admin/topups` |
| `pricing`、`modelEdit` | `/admin/models` GET/POST、`/admin/models/status`、`/admin/models/price` | 模型目录、启停与改价已有；编辑页需要的上下文/渠道成本/毛利需按现有 `Model`、`Provider` 字段映射或扩展 |
| `channels`、`channelEdit`、`importModels` | `/admin/channels`、`/admin/channels/discover`、`/admin/models/import`、`/admin/providers` | 渠道管理、探测导入与熔断观测已有；凭证仅回显“已配置”，符合页面设计 |
| `reconcile`、`diff` | `/admin/reconcile-check` | 返回检查总数与不一致租户列表；缺少单租户差异明细、时间线与只读检查记录接口 |
| `audit`、`trace` | `/admin/audit` | 返回客服审计日志列表；缺少按会话/请求聚合的执行追踪详情接口，需组合审计日志与 agent trace 或补专用查询 |
| `agent`、`cs`、`csConfirm`、`try`、`raw` | `/admin/chat`、`/admin/customer-service` GET/POST、推理 `/v1/chat/completions` | 管理端 AI 客服、客服配置读取/保存与接口调试已有；配置保存需携带版本乐观锁字段并展示生效版本；原始响应页读取 SSE 流，需要前端流式解析与逐帧展示 |

## 5. 必须先解决的阻塞项

1. **统一身份与授权桥接**
   - 浏览器统一走 Keycloak OIDC；Java 服务直接校验 JWT。
   - Gateway 管理端、Billing 工作台、mall-bff 秒杀接口补充 Keycloak JWT 校验，或提供由 Keycloak JWT 换发的内部会话；管理端接受 `platform-operator`/`admin` 角色并继续要求 MFA。
   - Billing 增加工作空间成员与角色（Owner/Developer/Billing Viewer），把 `subject_id` 绑定到 `workspace_id`；工作台所有请求从已验证 `sub` 推导可访问的工作空间，禁止接受请求体里的租户号作为身份。
   - 移除或限制旧的密码登录与 `agw_user`/`agw_admin` 浏览器路径，保留内部脚本兼容接口并单独隔离。
2. **目录与内容读模型**
   - 为商城首页、栏目、搜索、商品详情、店铺页提供桌面端所需字段与公开或登录可见策略。
   - 补齐栏目/编排、店铺资料、商品图片与规格、库存展示、评价聚合读模型。
   - 提供媒体上传与静态资源服务，承载商品图、评价实拍、售后凭证、头像。
3. **工作空间与结算授权**
   - 结算前按权益类型校验目标工作空间权限；支持用户从已授权工作空间中选择受益方，并在订单中冻结工作空间快照。
   - 修复“仅默认工作空间”与“纯数字订单也收固定运费”的合同差异，明确运费规则按履约类型计算。
4. **本地支付与履约闭环**
   - 配置本地支付渠道（`mock` 或 `http` 模拟服务）并提供可调用的签名回调触发方式，让收银台能完成 `PENDING_PAYMENT → PAID` 状态流转。
   - 补齐买家物流与数字权益发放结果读接口，支持订单详情、物流追踪与数字订单详情页。
5. **运营与管理能力补齐**
   - 商品审核队列、运营代建商品、栏目管理、券模板管理、工作空间成员管理、对账明细、审计追踪、商家经营概览等接口按页面顺序补齐。
   - 给 `query-api` 增加网关鉴权和运营角色校验，并扩展时间序列、样本量、数据质量与维度元数据。
6. **行为采集接入**
   - `behavior-collector` 接受的行为类型为 `ProductExposed、PageViewed、SearchPerformed、ProductClicked、CouponOfferExposed、ConversationOpened、ConversationMessageSent`，事件要求登录主体、`consent` 为真、payload 字段严格匹配白名单，且时间偏差不超过 24 小时。
   - 在 `customer-web` 的 `telemetry` 包中按目录生成事件批次，记录曝光与点击关联 ID；匿名浏览与未同意用户先不发送事件，页面仍正常浏览。

## 6. 推荐实施顺序

1. **阶段 0：可运行的桌面壳与统一接入层**
   - 建立 `apps/customer-web`、`apps/operations-web` 与 `packages/web`；复用 `docs/design-v2` 桌面 CSS 与模板函数，移除或跳过移动端相关入口。
   - 实现 `auth`（OIDC PKCE、刷新、401/403 路由守卫）与 `api-client`（同源前缀、错误归一、金额/时间格式化、幂等键、版本透传）。
   - 打通同源代理与 Keycloak 外部 issuer，完成登录 → 选择入口 → 按角色进入桌面的冒烟。
2. **阶段 1：买家垂直链路**
   - 目录读接口扩展 → 首页/商品列表/详情 → 购物车 → 结算预览/确认 → 支付模拟回调 → 订单与售后 → 优惠券/评价。
   - 用同一真实账号走通“浏览、加入购物车、提交订单、确认支付、查看订单、申请售后”，作为端到端验收基线。
3. **阶段 2：商家中心垂直链路**
   - 入驻与店铺列表 → 商品草稿/提交/价格 → 店铺订单与发货 → 售后处理 → 评价回复。
   - 同步补商品审核队列、库存/流水、经营概览与媒体上传。
4. **阶段 3：AI 工作台与 AI 管理**
   - 先完成 Keycloak 到 Billing 工作空间的授权桥接，再接入概览、模型目录/对比、API Key、余额/流水、月卡订阅。
   - 管理端接入总览、销售、账单、兑换码、套餐、模型定价、渠道/熔断、对账、审计与客服配置。
5. **阶段 4：平台运营与增强能力**
   - 经营分析查询页、商家/商品审核、评价审核、举报治理、售后仲裁、履约队列。
   - 补栏目编排、优惠券运营、秒杀活动创建、客服审计追踪、工作空间成员协作与客服历史。
6. **每阶段验收**
   - 组件与 API 客户端使用 fake 覆盖：401 跳转、403 页面、409 版本冲突重新加载、幂等重试、金额精度。
   - 桌面端 E2E 覆盖 OIDC 登录、角色边界（客户/商家员工/店主/平台运营/AI 管理）、购买支付、售后、商家发货、平台审核与投诉处理。
   - 静态构建后检查路由直达、刷新、登出与错误页；仅在桌面视口验证，本次不纳入移动端用例。
