# AI 客服商城工具接入对话循环：2026-12-15

本次改动把已存在的受控商城工具接入 `/chat` 对话循环，并补齐优惠券读取，使
「AI 推荐 → 预览确认 → 加购物车」和「AI 售后申请」可以通过自然语言会话完成。

## 改动

### 独立买家令牌通道

- 买家 Keycloak 令牌走 `X-Buyer-Authorization: Bearer <token>` 请求头，与
  `/chat` 的租户 API key（`Authorization`）分离。`BuyerTokenFromRequest`
  只读买家头，租户 key 不会成为商城买家身份。
- gateway `/portal/chat` 原样转发 `X-Buyer-Authorization`；agent 通过
  `COMMERCE_TRADE_URL` 配置 trade-service 地址。两者同时存在时，本轮请求
  构造 `CommerceRuntime` 并把商城工具定义提供给模型；缺少买家令牌时工具集
  保持关闭，系统提示要求模型说明需以商城买家身份登录。
- 预览签发的 `ConfirmationToken` 存入 `pendingAction.CommerceToken`；令牌
  MAC 密钥与已消费 nonce 集合在 agent 进程内共享，因此一次请求生成的预览可在
  下一次「确认」请求中消费且只消费一次。

### 工具接入

- 只读工具：`search_products`、`compare_products`、`get_order`、
  `get_after_sale`、`get_coupons`，在 `llmLoop` 中即时执行并写审计/trace。
- 写工具：`add_to_cart`、`request_after_sale`，先以当前购物车版本或解析后的
  精确命令调用工具层生成预览与一次性令牌，用户回复确认后消费令牌执行；令牌
  过期、已用、不匹配或购物车版本变化时清除挂起状态并提示重新预览。
- `HTTPCommerceReader.Coupons` 调用 trade `GET /api/me/coupons`，解码
  `coupons[].couponId/status/title`；`CommerceCoupon` 增加 `Title` 字段。
- `CommerceTools` 增加 `CatalogReader` 可选接口与 `SearchProducts`、
  `CompareProducts`，用于只读商品推荐与比较。

## 验证

```text
go test ./services/agent/agent \
  -run 'TestBuyerTokenFromRequest|TestCommerceReadTools|TestCommerceWritePreview|TestCommerceAfterSale|TestCommerceToolsStayClosed|TestHTTPReader|TestNaturalLanguageYes|TestConfirmationToken' \
  -count=1
ok github.com/frostloom/my-market/services/agent/agent

go test ./services/gateway/internal/handler -run 'TestPortal' -count=1
ok github.com/frostloom/my-market/services/gateway/internal/handler

go test ./deploy/compose -count=1
ok github.com/frostloom/my-market/deploy/compose
```

`commerce_chat_loop_test.go` 覆盖 `/chat` 读工具与预览→确认全链路；它和既有
`chat_test.go` 一样使用本机 MySQL/Redis 测试库，本环境未启动这组容器，因此
只完成编译检查（`go test -run TestDoesNotExist`）。

## 边界

- 本次验证未启动真实 trade-service / Keycloak Compose 栈；跨语言真实令牌链路
  仍由 `tests/e2e/agent_commerce_tools_test.go` 的 E2E 覆盖，待栈启动后执行。
- 买家令牌仅用于本轮工具调用；工具不提供商户决定、退款或履约操作。
