# 前端完善与接口字段对齐证据（2026-12-21）

基线：`feat/frontend-completion` @ `39aa5e82`，合并 `origin/main` @ `992818ec` 后得到 `9661182b`，并接入剩余生产就绪工作树中的前端、静态部署清单与文档改动。验证范围限定在本地工作区；外部服务商、正式运营账号与目标集群验收见 [剩余生产就绪项补齐证据](remaining-production-readiness-2026-12-21.md)。

## 1. 客户站与运营站页面闭环

- **客户站：** 补齐举报提交/证据/申诉时间线页、秒杀活动与预约/凭证查询页、售后详情页、消息会话完整操作、订单评价与售后入口、结算地址选择/新增与预览确认、AI 客服流式输出与卡片二次确认、工作空间成员/密钥/用量管理与账单展示；商品详情接入图片画廊与属性列表。导航与路由覆盖 20 个页面入口。
- **运营站：** 补齐 AI 管理端渠道、模型、套餐、凭证、客服配置、助手流式对话与干预页，商家消息与订单操作，运营履约与售后操作，经营分析、举报治理、栏目编排、秒杀运营、优惠券运营页面；路由按商家角色与平台角色分流。
- **共享前端包：** `@my-market/web-api-client` 补齐举报、秒杀、工作空间成员更新与密钥状态、管理端流式聊天与查询参数删除等方法；`@my-market/web-auth`、`@my-market/web-ui` 补充对应测试与样式。

## 2. 前后端接口字段对齐

- **消息与评价时间字段：** Java `DurableMessage` 与 `Review` 增加 `createdAt`，Jdbc 存储读取 `created_at` 并在创建后返回该字段；Edge 会话消息视图与 Trade 评价视图同步输出 `createdAt`，前端消息与评价列表按实际字段展示时间。
- **运营渠道熔断字段：** 渠道管理页按后端返回的 `breaker_state`、`consecutive_fail`、`next_closed_at` 展示熔断状态、连续失败次数与下次恢复时间。
- **工作空间概览字段：** 工作空间概览按后端返回的余额字段展示，移除不存在的 `updated_at` 卡片。
- **AI 模型管理：** 新建模型表单将 `context_len` 默认值设为 `4096` 并校验为正整数；标签字段兼容 JSON 字符串与数组，展示为可读标签。
- **商品详情契约：** `ProductView` 增加 `images` 与 `attributes` 可选字段，商品详情页展示多图切换与属性键值；[前端接入契约](../specs/frontend-backend-integration-contract.md) 同步字段与页面映射。

## 3. 浏览器 E2E 与前端测试

- 确定性 Playwright 套件 10 条通过，覆盖商品浏览与结算地址快照、账户地址簿新增、AI 客服二次确认、秒杀购买与预约刷新、栏目编排、商家库存与概览、举报证据与知识库文档、AI 干预与 A2A 指标、商家角色访问边界、AI 套餐结构化编辑。
- Vitest 47 条通过：客户站 17、运营站 12、API 客户端 7、认证 5、遥测 4、UI 2。
- 前端验证命令：

```bash
pnpm -r typecheck
pnpm -r test
pnpm -r build
```

## 4. 后端与部署回归

- `./gradlew :services:commerce:commerce-core:test :services:commerce:trade-service:test :services:commerce:edge:test --console=plain`：BUILD SUCCESSFUL（包含消息与评价 `createdAt` 回归、商品图片/属性契约、退款补券冻结规则与 Trade 售后接线）。
- `go test ./deploy/... ./tests/chaos/... -count=1`：通过（含 configMap 与 Kustomize 新组件、kind-live、mysql-backup、order-worker）。
- `go vet -tags e2e_local_gaps ./tests/e2e` 与 `go test -tags e2e_local_gaps ./tests/e2e -run '^$' -count=1`：通过。
- `python3 -m unittest discover -s scripts`：68 项通过。
- `make verify-platform-plans`：151 项测试通过，26 份文档校验通过。
- `git diff --check`：无空白错误。

## 5. 剩余边界

- 后续补齐 WebSocket 私聊、媒体上传、物流轨迹、秒杀活动创建、商家商品编辑与工作空间账单闭环见 [前端剩余缺口补齐证据](frontend-remaining-gaps-2026-12-21.md)。
- Kind 活测试与浏览器 live 套件按 [本地验收缺口补齐证据](local-acceptance-gaps-2026-12-21.md) 与 [剩余生产就绪项补齐证据](remaining-production-readiness-2026-12-21.md) 的命令在具备端口转发、临时令牌与 Kind 集群时执行；本次本地回归通过编译、确定性浏览器与单元/持久化测试验证。
- 目标生产集群的不可变镜像 digest、托管数据组件、备份恢复演练、真实供应商凭据、正式运营账号与真实秒杀 cohort 在部署环境按 `deploy/kustomize/PRODUCTION.md` 与相关 Runbook 验收。
