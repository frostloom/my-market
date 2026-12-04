mall-bff：商城 BFF 网关服务，R1 阶段实现（代码位于根模块 github.com/frostloom/my-market）。

## 管理端（Task8）

`/api/v1/admin/*` 使用 billing 管理员会话（`agw_admin` cookie 或 `X-Admin-Token`），
每个请求实时重验 `GET {BILLING_ADMIN_ADDR}/admin/auth/me`，不缓存权限。该出站请求同时带
机器凭据 `X-Control-Token`（`CONTROL_PLANE_TOKEN`）与人类会话 `X-Admin-Token`，两者角色独立。Cookie 写操作
需要同源 `Origin` 与 `X-CSRF-Token`（会话绑定 HMAC）；脚本 header 凭据可不带 Origin。
配置：`MALL_ADMIN_ORIGIN`（`scheme://host[:port]`）、`MALL_ADMIN_CSRF_SECRET`（≥32 字节）、
`BILLING_ADMIN_ADDR`。任一缺失/非法时管理接口 503，普通用户 API 不受影响。契约见
`docs/spec/api-contract.md` §9。
