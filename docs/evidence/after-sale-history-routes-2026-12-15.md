# 售后历史后端路由：2026-12-15

本次补齐买家与商家查看售后历史的 HTTP 路由，使售后域在平台开放队列之外也能按
调用方身份读取申请记录，返回全部状态（`REQUESTED`、`REFUNDING`、
`REFUND_UNKNOWN`、`SUCCEEDED`、`REJECTED`、`CANCELLED`）。前端页面不在此次
后端路由范围。

## 路由与授权

| 方法与路径 | 调用方 | 作用域与授权 | 结果 |
|---|---|---|---|
| `GET /api/me/after-sales?limit=100` | 买家 | 使用已验证 principal 的 `subjectId` 过滤 `after_sale_request.subject_id` | 本人售后列表，按 `created_at DESC, id DESC` 排序，`limit` 默认 100、限制 1..500 |
| `GET /api/me/after-sales/{requestId}` | 买家 | 同时按 `id` 与 `subjectId` 查询 | 本人一条售后；他人或不存在返回 404 `NOT_FOUND` |
| `GET /api/shops/{shopId}/after-sales?limit=100` | 商家 | 通过 `ShopMembershipService.authorize(subjectId, shopId, VIEW_ORDERS)` 校验成员身份后再查询 | 店铺售后列表，全部状态、最新在前、`limit` 限制 1..500；非成员返回 403 `FORBIDDEN` 且不触发查询 |
| `GET /api/shops/{shopId}/after-sales/{requestId}` | 商家 | 同上成员校验，并按 `id` 与 `shop_id` 查询 | 店铺一条售后；其他店铺或不存在返回 404 `NOT_FOUND` |

响应条目字段：`requestId`、`lineId`、`shopId`、`subjectId`、`productName`、
`quantity`、`refundCents`、`reason`、`status`、`version`、`generation`、
`createdAt`。

## 实现

- `services/commerce/trade-service/src/main/java/com/frostloom/market/trade/aftersale/AfterSaleHistory.java`：
  定义买家/商家列表与单条读取接口，以及 `Entry` 记录类型。
- `services/commerce/trade-service/src/main/java/com/frostloom/market/trade/aftersale/JdbcAfterSaleHistory.java`：
  从 `after_sale_request` 读取全部状态，列表按创建时间与 id 倒序并限制为 1..500
  行；通过 `order_line` 只读关联 `commerce.product` 取商品名（缺失时返回空串）；
  `reason` 与 `refundCents` 保持申请时的快照值。
- `services/commerce/trade-service/src/main/java/com/frostloom/market/trade/AfterSaleConfiguration.java`：
  注册 `afterSaleHistory` Bean。
- `services/commerce/trade-service/src/main/java/com/frostloom/market/trade/web/AfterSaleHistoryController.java`：
  暴露上述四条路由，买家路由取 `PrincipalContext.subjectId()`，商家路由在每次请求
  时校验店铺成员权限并映射 `EntryView`。

## 验证

```text
./gradlew --no-daemon :services:commerce:trade-service:test \
  --tests 'com.frostloom.market.trade.web.AfterSaleHistoryControllerTest' \
  --tests 'com.frostloom.market.trade.web.AfterSaleHistoryHttpTest' \
  --tests 'com.frostloom.market.trade.aftersale.AfterSaleHistoryPersistenceTest' \
  --tests 'com.frostloom.market.trade.web.AfterSaleQueueControllerTest' \
  --tests 'com.frostloom.market.trade.web.AfterSaleAuthorizationTest'
```

结果：`BUILD SUCCESSFUL`。新增测试断言：

- `AfterSaleHistoryControllerTest`：非成员读取店铺列表/详情被拒绝且不调用查询；
  买家列表与详情只返回本人 scope 内的记录，他人请求返回 `NoSuchElementException`；
  成员按店铺读取列表与详情，外店请求缺失；`limit` 原样传给读取接口。
- `AfterSaleHistoryHttpTest`：MockMvc 验证 `GET /api/me/after-sales`、
  `GET /api/me/after-sales/{id}`、`GET /api/shops/{shopId}/after-sales`、
  `GET /api/shops/{shopId}/after-sales/{id}` 的路径映射、JWT subject 传递、
  403/404/401 响应与 JSON 字段。
- `AfterSaleHistoryPersistenceTest`：真实 MySQL 上验证买家与店铺列表包含已完成与
  进行中状态、最新在前、`limit` 生效、买家按 subject 隔离、店铺按 shopId 隔离、
  单条详情 scope 校验，以及商品名关联和申请快照字段。

完整模块回归：

```text
./gradlew --no-daemon :services:commerce:trade-service:test
```

结果：`BUILD SUCCESSFUL in 3m 51s`，trade-service 全量测试通过。

## 边界

- 路由通过 Controller 单测、MockMvc 路由测试与真实 MySQL 持久化测试验证；本轮
  没有在本地运行中的 Compose 栈上重放 HTTP 请求，前后端联调时可用已签发 JWT
  直接调用上述路径。
- 前端页面不在此次后端路由范围；Web 端的买家/商家售后历史页面留待前端任务。
