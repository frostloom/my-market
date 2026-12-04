# mall-bff API 契约（spec/api-contract.md）

> 依据 [PRD.md](../PRD.md) v0.5（D14/D15/D17/D18）。mall-bff 的对外 REST 契约；调用方为**商城 Web 双前端**（用户端 + 管理端，R6）；变更先改本文档。
> 基地址：`http://<host>:18090/api/v1`

---

## 0. 通用约定

> **同源托管**：生产环境商城双前端（mall-user / mall-admin）由 mall-bff go:embed 托管，与 API 同源（无 CORS）；开发期 Vite devServer 将 `/api` 代理至 `http://127.0.0.1:18090`。

### 0.1 鉴权

| 项 | 约定 |
|---|---|
| 凭证 | `Authorization: Bearer <会话token>`（登录获得；**不是** API key，API key 仅用于 gateway /v1） |
| 验证 | mall-bff 经 gateway `:18080 /auth/*` 代理验证（透传为 agw_user cookie），派生 tenant_id |
| 无需鉴权 | `POST /auth/register`、`POST /auth/login`、`POST /payments/callback`（回调走验签） |
| 会话有效期 | 12 小时（billing 既有）；过期返回 MALL_10002 |

### 0.2 错误模型

所有非 2xx 响应体：

```json
{ "error": "人话描述", "code": "MALL_30003", "retryable": false }
```

### 0.3 分页（游标）

- 键集分页：排序键 `(created_at DESC, id DESC)`；
- `cursor` = Base64(`created_at,id`) 不透明令牌，首页不传；
- `page_size` 默认 20、上限 50；
- 响应：`{"items":[...], "next_cursor":"..." | null, "has_more":bool}`；`next_cursor=null` 即到底（前端显示"已经到底了"）。

### 0.4 幂等

| 操作 | 机制 |
|---|---|
| 下单 | `Idempotency-Key` 头必填；作用域 `(tenant_id, key)`；同 key 同 payload 返回原单（201，与首次一致——重放响应与首次创建同形），不同 payload 拒绝 MALL_30003 |
| 支付回调 | Provider 回调天然重试，`payment_records` + 订单状态条件更新幂等（`uk_order_provider_trade` 组合唯一键 DB 兜底）；重复回调返回当前状态 200 |
| Credit/冲退 | billing `uk_ref(ref_type, ref_id)` 唯一索引，重复 no-op |
| 秒杀抢购 | `(activity_id, tenant_id)` 唯一索引 |

---

## 1. 错误码全表

| code | HTTP | retryable | 含义 |
|---|---|---|---|
| MALL_10001 | 401 | false | 未登录 / 会话无效 |
| MALL_10002 | 401 | false | 会话过期（重新登录） |
| MALL_10003 | 409 | false | 用户名已被占用 |
| MALL_10004 | 401 | false | 用户名或密码错误 |
| MALL_10005 | 400 | false | 参数校验失败（error 内含字段说明） |
| MALL_10006 | 429 | true | 请求过于频繁（per-tenant 计数器：默认 120 req/min） |
| MALL_10007 | 403 | false | 管理员权限不足（管理会话有效但角色非 admin；Task8 管理 API） |
| MALL_20001 | 404 | false | 商品不存在 |
| MALL_20002 | 409 | false | 商品已下架 |
| MALL_20003 | 409 | false | 库存不足 |
| MALL_20004 | 409 | false | 购物车行数超上限（20） |
| MALL_20005 | 400 | false | 商品数量超限（qty>99 或 <1；**订阅商品 qty 必须=1**——加购/合并/改量/下单四口同守，R2.5 起） |
| MALL_20006 | 404 | false | 品类不存在 |
| MALL_30001 | 404 | false | 订单不存在 |
| MALL_30002 | 409 | false | 订单状态不允许该操作（如已支付再支付/已关闭再退） |
| MALL_30003 | 409 | false | 幂等键冲突（同 key 不同 payload） |
| MALL_30004 | 404 | false | 支付单不存在 |
| MALL_30005 | 400 | false | 回调验签失败 |
| —— | — | — | *编号 30006 历史上被删除后未复用，跳号保留（防止旧客户端误配语义）* |
| MALL_30007 | 400 | false | 订单含不可购类型组合（如混入 recharge——recharge 仅直购） |
| MALL_30008 | 409 | true | 履约进行中，稍后再试 |
| MALL_30009 | 409 | true | 报价已变更（秒杀到期改价），需按当前报价重新确认；响应另带 `quote` 对象 |
| MALL_40001 | 409 | false | 秒杀活动未开始/已结束 |
| MALL_40002 | 409 | false | 已抢完 |
| MALL_40003 | 409 | false | 不可重复抢购（每人限 1） |
| MALL_40004 | 429 | true | 秒杀限流（令牌桶） |
| MALL_40005 | 404 | false | 抢购凭证不存在 |
| MALL_50001 | 500 | true | 内部错误 |
| MALL_50002 | 504 | true | 下游超时 |
| MALL_50003 | 503 | true | 下游不可用（billing/goods 暂不可达） |

---

## 2. 认证

### POST /auth/register（无需鉴权）
请求 `{"username":"a-z0-9_- 3-32位","password":"8-72字节"}`
成功 200 `{"id":..,"username":"..","tenant_id":..,"session_token":".."}`
错误：MALL_10003（占用）/ MALL_10004 语义不适用 / MALL_10005（格式）/ MALL_10006（billing 槽位 4 并发满 → 透传 429）

### POST /auth/login（无需鉴权）
请求同上。成功 200 同 register。错误：MALL_10004 / MALL_10006。

### POST /auth/logout
成功 200 `{}`（撤销当前会话）。幂等：重复调用 200。

---

## 3. 商品

### GET /categories
200 `{"items":[{"id":1,"name":"精选","sort":1}, ...]}`（六个品类，精选为运营位）

### GET /goods?category_id=&cursor=&page_size=
200 `{"items":[Goods], "next_cursor":"...|null", "has_more":bool}`
`Goods`：`{"id":..,"type":"general|recharge|subscription","name":"..","subtitle":"..","price_cent":..,"orig_price_cent":..,"face_value_cent":..,"bonus_cent":..,"image_url":"..","stock":..,"ref_plan_id":..,"on_sale":true,"category_id":..,"limited":bool,"sale_mode":"ordinary|preparing|promotion","active_promotion_id":..,"sale_mode_version":..,"effective_price_cent":..,"promotion_deadline_ms":..}`（recharge 附 `token_estimate`（按模型价换算的营销展示，不作入账依据））。

`price_cent` 始终是当前普通售价；`effective_price_cent` 在有效活动期间是冻结秒杀价，准备期间及截止/停止之后为当前普通售价。已受理秒杀订单的恢复报价使用其活动冻结普通价，与后续新普通订单分开。`sale_mode` 是请求时的有效模式；`active_promotion_id`/版本保留原投影及恢复信息，过期但尚未持久化停止的商品仍可能有活动指针。`promotion_deadline_ms` 是活动有效截止的 Unix 毫秒（无活动为0，过期活动可保留历史截止），不是付款期限；客户端按 `sale_mode` 判断购买通道，不凭非零截止显示可抢购。管理活动准备/有效期间普通购买返回 MALL_40001；旧 legacy 秒杀购物车阻断仍按既有 MALL_30007。
错误：MALL_20006。

### GET /goods/{id}
200 `Goods`（含详情富文本 `detail`）。错误：MALL_20001。

---

## 4. 购物车

| 端点 | 语义 |
|---|---|
| GET /cart | 200 `{"items":[{"id":..,"goods":Goods,"qty":..}],"total_cent":..}` |
| POST /cart/items | body `{"goods_id":..,"qty":1}`，upsert（同商品合并 qty）；上限 20 行、qty≤99；**subscription 商品 qty 恒 1（MALL_20005）**；recharge/秒杀商品返回 MALL_30007 |
| PATCH /cart/items/{id} | body `{"qty":..}`；qty=0 等价删除；正数量在事务内重新检查商品在售、类型及活动模式，准备/促销不可绕过，删除仍允许 |
| DELETE /cart/items/{id} | 200 `{}`；幂等 |

错误：MALL_20001/20002/20004/20005/30007。

---

## 5. 订单

### POST /orders（头：Idempotency-Key 必填）
请求二选一：
```json
{"kind":"recharge","goods_id":123}
{"kind":"cart","from_cart":true}
```
成功 201 `{"order_no":"M2026111812345612ab34","status":"created","amount_cent":..,"items":[行快照],"pay_params":{...Provider 创建支付单返回}}`
行为：recharge 直购建单；cart 结算建混合单（general+subscription；行级价格快照）；下单事务内同库直扣 general 行库存。
错误：MALL_10005/20001/20003/30003/30007。

### POST /orders/{no}/pay
触发 Provider 支付（mock：内部即刻回调）。200 `{"status":"paid|created","payment":{...}}`。幂等：已支付返回当前状态（MALL_30002 仅用于已关闭/已退）；订单存在在途支付单（`payment_records` status=created，PRD §5.2）时复用同一 `trade_no`，不重复向渠道建单——并发双击不会拉起两笔支付。

**版本报价确认（managed 秒杀单）**：当 `GET /orders/{no}` 返回非 null `quote` 时，`/pay` 必须带严格确认体 `{"quote_version":1,"amount_cent":80}`（16KiB 上限；拒绝重复/未知/null/负数/溢出/尾随 JSON）。服务端不会自动填充改价后的新价：空 body、版本或金额与当前报价不符（含 GetOrder 与建单之间跨 D 改价）→ **409 `MALL_30009` retryable=true**，响应体在标准错误形状上追加当前 `quote` 对象，且**不分配 trade、不触发 Provider 回调**。成功建单的 `BeginPaymentReply.quote` 决定实际回调金额（不复用 GetOrder 旧金额）。ordinary/legacy 单（`quote` 为 null）保持空 body 兼容，`expected_quote_version=0`。

### POST /payments/callback（无需会话鉴权，走验签）
Provider 异步回调入口（mock/stripe test 均打到此处）。成功 200 `{"order_no":"..","status":"paid"}`（重复回调幂等返回当前状态）。验签失败 MALL_30005。

当 `ORDER_PROVIDER_REFUNDS=on` 时，一笔已验签但无法按当前报价成交的成功扣款（旧报价/错额/关单/额外交易）不再走旧的「直接落 refunded」路径，而是同事务写入耐久渠道补偿意图（payment 置 `6 refund_pending`，订单终态不变），200 响应在标准形状上追加可选 `compensation_status`：`pending`（已排队待渠道补偿）/`manual_review`（未知/未接渠道，仅人工处理，不执行）/`refunded`（渠道补偿已完成）；普通正常成交与 `GET /orders` 常规响应不带该字段。矛盾回调（同 provider/trade 不同金额/归属/原文）保留首证据并在 `mall_failed_messages`（source=`mall_payment_callbacks_v1`）耐久隔离，仍 200 受理但绝不伪造 refunded。该能力仅针对异常成功扣款的渠道补偿，不表示已接入真实资金渠道，也不改变普通用户主动退款语义（managed 用户主动 RefundPaid/Fulfilled 仍为 not-ready）。

### GET /orders?cursor=
200 同分页结构；`Order`：`{"order_no","status","amount_cent","items":[...],"created_at","paid_at","fulfilled_at","closed_reason","quote"}`

`quote`（managed 秒杀单；ordinary/legacy 为 `null`）：`{"version","phase":"promotion|ordinary","amount_cent","discount_deadline_ms","payment_deadline_ms"}`，epoch 毫秒，`payment_deadline_ms` 恒为 `discount_deadline_ms + 30min`。managed 单读取时按当前 SQL 截止重裁决，跨 D 会返回改价后的 `amount_cent` 与新 `quote`。

### GET /orders/{no}
200 `Order`（前端轮询履约结果用）。错误：MALL_30001。

### POST /orders/{no}/cancel
仅 `created` 可取消 → closed(user) + 回补库存。幂等：已 closed 返回 200。错误：MALL_30002。

### POST /orders/{no}/refund
规则（D15）：`paid`→直接退（先作废 pending 履约行）；`fulfilled`→recharge 行 min(行额度,当前余额) 冲退、general 行直退、subscription 行不退费=退订语义。200 `{"status":"refunded","refund_cent":..}`。错误：MALL_30002/30008。

---

## 6. 秒杀

### GET /seckill/activities
200 `{"items":[{"id":..,"goods":Goods,"seckill_price_cent":..,"remain":..,"start_at","end_at","status":"upcoming|ongoing|ended"}]}`

### POST /seckill/{id}/buy
成功 202 `{"voucher":"M20261118123459000001","status":"queued"}`（凭证=order_no，21 字符 `M+14+6` 或 managed `S+14+6`，seckill 服务预生成；成交价格须 ≥1 分）。`S` 凭证只在部署显式开启 `SECKILL_MANAGED_INGRESS=on` 且启动校验（RocketMQ transport、完整 quote+lease 布局、注入 Redis、依赖健康）通过后产生，默认关闭；`M` 旧凭证行为不变。`S` 消息发布结果不确定时不回补库存/不调用旧释放路径，返回可重试 503，原 pending/index 保留由 republish 收敛。
错误：MALL_40001/40002/40003/40004。活动成交价格须至少1分；充值类 `face_value_cent+bonus_cent` 须>0且不超过账务上限。防重靠活动/租户唯一索引，内部订单幂等键使用保留的 `seckill:` 命名空间，普通 `/orders` 不得使用与此前缀在数据库排序规则下等价的键。

发布结果未确认时仍返回可重试503，不把未知Kafka结果当作成功或盲目回补。客户端即使未收到凭证，也可用下面的活动/会话查询恢复入口。

### GET /seckill/{id}/reservation
200 返回当前会话租户在该活动中的 `{"voucher","status","order_no"}`，字段与凭证查询一致。未落库的合法预留返回 `queued`/空 `order_no`；建单意图完成后才返回 `pending_payment`。`tenant_id` 只由认证会话提供，body/query中的同名字段不生效；不存在返回404/MALL_40005，依赖失败或买家标记存在但预留/票据不能确证时返回可重试503，不伪装不存在。该接口用于抢购响应丢失或发布结果不确定后的找回，不重新扣库存、不重新发布消息。

### GET /seckill/orders/{voucher}
200 `{"voucher","status":"queued|pending_payment|paid|fulfilled|timeout|cancelled","order_no"}`
`pending_payment` 只在建单 outbox 已完成后返回（此时 `order_no` 才存在）；落库票据但建单意图仍 pending 时继续返回 `queued`/空 `order_no`，避免客户端拿到尚不存在的订单号支付而 404。
错误：MALL_40005（404，租户不匹配隐藏存在性）。四条秒杀路由均需要 Bearer 会话；活动号须正整数、凭证须 `M` 或 `S` +20 位数字（`S` 序列须 1..999999），非法参数 400/MALL_10005；未配置 client 503/MALL_50003。buy 挂 Redis TIME 真令牌桶，capacity=5、refill=10/min（Task9 rulings §6）；tenant 只取服务端身份，不信任 body/query。BFF→秒杀的全部业务RPC须且只须一个合法 `x-control-token`；健康RPC保持开放，Compose不发布秒杀gRPC到宿主。

`timeout` 仅在 mall-order 权威订单 `created_at +15min` 过期成功后返回，ticket age 不代替 deadline；重复/迟到回调保留已关闭终态、退款流水幂等（Task9 rulings §9）。已履约订单后续退款仍参与票据同步并转为 `cancelled`，但不释放活动买家标记，也不回补秒杀库存。

**旧 M 归一化（Task9b2b，内部，非公开 HTTP）**：旧秒杀活动被持久冻结（`mall_legacy_cutovers`）后，其 created 旧订单须经显式普通价确认与归一化才继续可用。此过程只通过内部 RPC `OrderService.NormalizeLegacySeckillOrder(order_no=1, cutover_id=2) → OrderReply` 与 `seckillctl normalize-legacy` 驱动，**不新增公开 HTTP 路由**。归一化后订单进入受控报价核心：`quote.phase` 按冻结 D 裁决（D 前促销价、D 起普通价、D+30min 起 closed(timeout)），`quote.version` 从 1 开始；`GET /orders/{no}` 与 `/pay` 的版本确认语义与 managed 单一致。迁移进行中（cutover phase1/2 且订单尚无 origin）时，`/pay`、`/orders/{no}/cancel` 之外的支付/过期路径返回 **503 MALL_50003 retryable=true**（“旧秒杀订单迁移中，请稍后重试”），不按旧 15 分钟关单。普通 kind1/2 订单不受影响。

---

## 7. 我的信息

### GET /me/overview
200 `{"balance_cent":..,"recent_topups":[...最近10条],"subscription":{"active":bool,"plan_name":"..","tier_remain":[...]}|null}`
实现：mall-bff 持 X-Control-Token 调 billing gRPC GetBalance + admin topups/订阅查询（D14）。

---

## 8. 限流分层（D12）

| 层 | 对象 | 机制 | 超限 |
|---|---|---|---|
| mall-bff 基础 | per-tenant 全接口 | Redis 计数器 120 req/min | MALL_10006 |
| 秒杀入口 | 抢购端点 | 令牌桶（R4 压测定容） | MALL_40004 |
| gateway 数据面 | /v1 推理 | billing 既有 Redis Lua（不动） | gateway 既有行为 |

## 9. 管理端 API（Task8 冻结：管理会话 + CSRF）

管理端控制台（mall-admin）消费 `/api/v1/admin/*`。Task8 冻结的是**秒杀活动管理与失败任务恢复**；商品管理（增改/上下架/库存/定价）、订单查询/退款处置、销售统计等仍在 R6 前以增补形式冻结（PRD D18）。本任务不新增商户/租户平台。

### 9.1 鉴权与 CSRF

- 每个 `/api/v1/admin/*` 请求都实时调用 billing `GET {BILLING_ADMIN_ADDR}/admin/auth/me` 重验管理员会话（**不缓存权限**，也不复用用户会话 30s 缓存）；只接受 bounded JSON `{"username":<非空>,"role":"admin"}`。该出站请求同时携带**两个独立凭据**：私有 `X-Control-Token`（机器/服务鉴权，billing admin 全路由 `controlplane.WrapHTTP` 门禁）与人类会话 `X-Admin-Token`（`/admin/auth/me` 校验管理员角色）；两者缺一不可。机器 `CONTROL_PLANE_TOKEN` 永远不作为人类管理员身份，入站 `X-Control-Token` 也不能被当作管理员凭据或覆盖配置值。
- 凭据**恰好一个**：`Cookie: agw_admin=<session>` 或 `X-Admin-Token: <session>`。重复 cookie、重复头、cookie+header 混用、空/控制字符一律 401/MALL_10001，且在任何上游调用之前拒绝。`Authorization: Bearer` 不能成为管理员。
- 上游 401/403（会话无效/撤销）→ 401/MALL_10001；上游会话有效但 `role!="admin"` → 403/MALL_10007；依赖不可达/超时 → 503/MALL_50003 或 504/MALL_50002。
- Cookie 凭据的**每个**请求都要求单一 `Origin` 等于配置 `MALL_ADMIN_ORIGIN`；写操作（POST）另需单一 `X-CSRF-Token` = `hex(HMAC-SHA256(MALL_ADMIN_CSRF_SECRET, "mall-admin-csrf:"+session))`。`X-Admin-Token` 脚本凭据可不带 Origin/CSRF，但若带 Origin 必须同源；混用 cookie 不能借脚本路径绕过 CSRF。
- `MALL_ADMIN_ORIGIN` 只接受 `scheme://host[:port]`（无路径/query/fragment/userinfo）；明文 HTTP 仅限 loopback/内网服务主机。不信任 `Forwarded`/`Host` 推断 Origin。`MALL_ADMIN_CSRF_SECRET` ≥32 字节。三项配置（`MALL_ADMIN_ORIGIN`、`MALL_ADMIN_CSRF_SECRET`、`BILLING_ADMIN_ADDR`）任一缺失/非法 → 管理接口统一 503，**不阻断旧 BFF 启动**。
- `operator` 只来自已验证 `username`；请求体出现 `operator`/`tenant_id`/`admin`/`stop_at` 等身份字段直接 400/MALL_10005，绝不转发。内部 `x-control-token` 只由 BFF 出站注入（replace 而非 append），不向客户端回显。

### 9.2 路由

- `GET /api/v1/admin/csrf` → 200 `{"csrf_token":"..."}`，`Cache-Control: no-store`；同样需管理员验证与 same-origin。
- `GET /api/v1/admin/seckill/activities?after=&limit=&goods_id=` → 200 `{"items":[PromotionView],"next_after":..,"has_more":bool}`；`limit` 1..100，ID ≤2^53-1，`items` 恒为数组（空 `[]`）。
- `POST /api/v1/admin/seckill/activities` body `{goods_id,expected_sale_mode_version,seckill_price_cent,quantity,start_at_ms,end_at_ms}` → 200 `PromotionView`。
- `POST /api/v1/admin/seckill/activities/:id/stop` body `{expected_promotion_version}` → 200 `PromotionView`；stop 时刻由**服务端时钟**决定，不接受客户端 now/stop_at。
- `GET /api/v1/admin/seckill/failed?kind=managed_create&after=&limit=` → 200 分页；`kind` 仅 `managed_create`。
- `POST /api/v1/admin/seckill/failed/:kind/:id/requeue` body `{expected_generation,reason}` → 200 `{"requeued":true,"task_id":..,"kind":"managed_create"}`。
- `GET /api/v1/admin/order-tasks?kind=&after=&limit=` 与 `POST /api/v1/admin/order-tasks/:kind/:id/requeue` body `{expected_generation,reason}`：复用 Task7b token-protected `OrderService.ListFailedOrderTasks/RequeueOrderTask`；`kind ∈ fulfillment|deadline|failed_message|message_outbox|provider_refund`。

### 9.3 形状与错误

- `PromotionView`：`activity_id,goods_id,ordinary_price_cent,seckill_price_cent,quantity,start_at_ms,end_at_ms,effective_deadline_ms,stop_at_ms,promotion_version,sale_mode_version,promotion_state,allocation_id,allocation_source`；`promotion_state ∈ preparing|active|stopped|recovery_blocked`；`effective_deadline_ms = min(end_at_ms, stop_at_ms)`（无 stop 取 end）。列表含全部 policy2 状态（非仅公开上线态），按 ID 升序。
- 失败任务行只回 `task_id,kind,activity_id,voucher,generation,last_error,payload_sha256,payload_size`——**原文 payload 仅保留在 SQL/RPC，HTTP 不转发**。
- 写请求体严格 16 KiB、JSON 对象、无 missing/null/duplicate/unknown 字段、数值范围校验；坏参数在任何业务 RPC 之前 400/MALL_10005。
- 管理活动版本冲突沿用 MALL_30003→409；`recovery_blocked`/unsafe 恢复回 409/MALL_30008 或 503 明确 not-ready，**不 500、不泄露 SQL/密钥原文**。
- 缺失/不可执行的管理资源（活动、失败任务）统一 409/MALL_30008（人话“管理活动或任务不存在/不可执行”），不复用订单域 MALL_30001、不落 500；真实商品域不存在仍为 MALL_20001。
- 管理列表/详情对 goods 行缺失采用 `LEFT JOIN`：活动不会因商品被删而从管理视图消失，`sale_mode_version` 回 0 作为“商品缺失待恢复”信号；不臆造普通价、不改指针/库存/来源、不重建商品，Stop/重排仍对缺失锚点 fail-closed。
