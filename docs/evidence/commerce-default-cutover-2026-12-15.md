# 普通商城默认入口切换到 Java：2026-12-15

Java trade-service 已通过普通商城 parity 校验，但此前 Compose 里
`COMMERCE_ENTRY` 仍默认 `go`，新建环境会继续由旧 Go BFF 写商品、购物车和订单。
本次把 Java 设为唯一默认入口，保留 `go` 作为单变量回滚，并补齐 Trade 到
Billing 的默认接线。

## 改动

- `services/mall-bff/commerce_entry.go` 新增入口解析：
  - `COMMERCE_ENTRY` 为空或 `java` 时使用 Java 入口，Go BFF 对普通商城路径返回
    `503` 并指向 trade-service；
  - 显式 `go` 时启用旧实现作为回滚；
  - 其他值在 `main.go` 启动期报错退出，`NewApp` 直接调用时也按 Java 处理。
- `deploy/compose/docker-compose.yml`：
  - `mall-bff` 的 `COMMERCE_ENTRY` 默认值改为 `java`；
  - `trade-service` 的 `BILLING_TARGET` 默认 `billing:9101`，
    `BILLING_CONTROL_TOKEN` 默认复用 `CONTROL_PLANE_TOKEN`，让 CREDIT 与月卡
    订单付款后能调用 Billing 履约；
  - `.env.example` 与 `docs/runbooks/commerce-cutover.md` 同步默认值、回滚步骤
    和 Billing 接线说明。
- `deploy/compose/cutover_test.go` 断言 compose 默认 `java`，
  `deploy/compose/trade_fulfillment_wiring_test.go` 断言 Trade 的 Billing
  默认 target 与 token。
- `services/mall-bff` 测试夹具显式设 `CommerceEntry: "go"`，使原有路由测试继续
  覆盖回滚实现；入口测试分别覆盖默认 Java、显式 Go 回滚、未知值拒绝。

## 验证

```text
go test ./services/mall-bff -count=1
go test ./deploy/... -count=1
go build ./...
go vet ./services/mall-bff ./deploy/compose
```

全部通过。

## 边界

- 本次未启动 Compose 栈复跑 `TestCommerceParity`；入口行为、compose 默认值和
  Trade Billing 接线由 Go 单元/契约测试覆盖，真实栈 parity 记录见
  `docs/evidence/commerce-cutover-parity-2026-12-14.md`。
- 回滚仍使用 `COMMERCE_ENTRY=go` 重启 `mall-bff`；旧 Go 写入代码保留用于回滚，
  尚未删除。
