# 里程碑验收清单（spec/acceptance.md）

> **AI 域测试门禁口径**：历史失败名基线门禁已随旧评测工具于 2026-12-16 清理移除；当前 CI 直接执行 AI 域 Go 测试与 `tools/verify` 脚本测试。

> 每项可执行、可判定（命令级）；全绿才算里程碑完成。引用：[总体设计](../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md)。

> **当前状态（2026-12-21）**：本文件保留历史里程碑原始验收项与当时的命令口径，未勾选项不等同于当前未实现。当前实现、Kind 实跑与浏览器证据汇总见 [项目收尾验收证据](../evidence/project-closeout-2026-12-20.md) 与 [本地验收缺口补齐证据](../evidence/local-acceptance-gaps-2026-12-21.md)。R3 的 Win k3s、双架构 registry 推送与 R6 的旧 `web/` 双入口方案已被当前三节点 Kind + 重建后的 `apps/customer-web`／`apps/operations-web` 方案替代，保留原文供追溯。

---

## R0 迁移

> 2026-11-18 回填：R0 已完成（7/8 勾选；第 8 项旧仓归档=待用户操作，密钥子项已验通过）。

- [x] `ls my-market/ai-gateway/cmd` 与旧仓一致（7 个服务入口 + 工具齐全）；eval/、docs/、web/、scripts/ 已在（该目录 R2.6 结构归位至 `my-market/services/ai-gateway/`，模块路径不变）
- [x] 旧仓根 `.git`、logs/、.gocache/ **未**迁入（`du -sh my-market/ai-gateway`——R2.6 后为 `du -sh my-market/services/ai-gateway`——无 GB 级目录）
- [x] `go.work` 含两个模块：`github.com/frostloom/my-market` + `github.com/frostloom/ai-gateway`；`go build ./...` 两模块均零错误
- [x] `docker compose -f deploy/compose/docker-compose.yml --profile infra up -d` 起 MySQL 3307 / Redis 6381 / Kafka（宿主 29092 可 `kcat -L -b 127.0.0.1:29092`）
- [x] `docker compose --profile ai up -d` 起 gateway 全家（compose 显式 `GATEWAY_PORT=18080`）
- [x] `for p in 18080 9101 9103 9102 9105; do curl -sf localhost:$p/healthz; done` 全部 200（注：实际契约修正为 9103/9102/9105 /healthz + 18080 GET / + 9101 nc，见 R0 台账裁定）
- [x] 冒烟：注册租户 → curl `POST :18080/v1/chat/completions`（Bearer key）→ billing 查账出现 reserve+settle 两行
- [ ] 旧 GitHub 仓已归档，README 顶部指向 my-market；新仓无 .env/密钥（密钥子项已验通过；**旧仓归档=待用户操作**）

## R1 商城切片（goods/cart/order/bff）

> 2026-11-18 回填：R1 已完成（11/11 勾选；5 项全实测——smoke-r1.sh 两遍 PASS + SQL 三表实证，6 项部分实测——取消/上限/超时/过期 token 等分支引用 T3-T6 单测证据；原逐项核对表随历史工作区清理）。

- [x] `deploy/compose` 新增 `--profile mall`（bff 18090 / goods 9111 / order 9112）一键起
- [x] market 库按 db-schema.sql 建表（6 品类种子存在）
- [x] GET /categories、/goods 分页（游标翻页到底返回 next_cursor=null）、/goods/{id} 通过契约（api-contract §3）
- [x] 购物车 upsert/改量/删除 + 20 行/qty≤99 上限生效（超限返回 MALL_20004/20005）
- [x] general 下单：同库直扣库存；库存不足事务回滚返回 MALL_20003（`SELECT stock` 不变验证）
- [x] 幂等：同 Idempotency-Key 同 payload 重发返回原单；异 payload 返回 MALL_30003
- [x] 支付：mock Provider 异步回调 → paid + payment_records + fulfillment_tasks 同事务（`SELECT` 三表一致）；重复回调幂等
- [x] 履约：general 行 worker 执行后 fulfilled；人为 kill worker 重启后任务续跑（outbox 生效）
- [x] 超时：造 31 分钟前 created 订单 → 扫描后 closed(timeout) + 库存回补；主动取消同理 closed(user)
- [x] 错误模型：全部非 2xx 返回 `{error, code, retryable}`，码表与 api-contract §1 一致
- [x] mall-bff 鉴权：无 token 401（MALL_10001）；过期 token 401（MALL_10002）；per-tenant 120 req/min 触发 429（MALL_10006）

## R2 充值闭环

> 2026-11-19 回填：R2 已完成（6/6 实测 PASS；原证据表已随旧计划清理，历史版本见 Git 历史）。

- [x] billing 新增 Credit gRPC（billing.proto v1 扩展）：单测覆盖「正常入账 / ref 重复 no-op / 金额为正校验」
- [x] 旧 403 端点**未被打开**（`curl POST :18080/portal/recharge` 仍 403）
- [x] recharge 商品直购：下单→支付→worker Credit→fulfilled；/me/overview 余额 = 面值+赠送
- [x] 闭环主线：买包入账 → `POST :18080/v1/chat/completions`（同租户 key）→ 余额扣减 → admin topups 出现 ref_type=mall 流水
- [x] 断电演练：支付后立刻 kill -9 mall-order → 重启后 worker 补 Credit，topups 恰好一条（幂等验证）
- [x] 退款：paid 直退（无流水）；fulfilled 后退 min(行额度,余额)；消费部分余额后冲退金额 = min 验证

## R2.5 月卡

> 2026-11-19 回填：R2.5 已完成（4/4 达成；原台账已随旧计划清理，SMOKE R2.5 三轮 PASS，含免费窗口/超额 402/退订不退费）。

- [x] billing 新增 ActivateSubscription gRPC：幂等 ref、模拟月费校验、已有订阅=续一期（单测三分支）
- [x] 混合单（general+月卡）支付后：general 行发货 done、月卡行订阅生效、订单 fulfilled
- [x] 月卡生效后推理：窗口额度内 funding=subscription、余额不动（/me/overview 验证）；超额 402
- [x] 退款：混合单 fulfilled 退款 → general 行回补、月卡行退订语义（当期保留、不退费）

## R2.6 仓库结构统一（计划外里程碑，2026-11-19）

- [x] ai-gateway 整体迁入 services/（17,075 文件 100% rename，零语义改动；门禁三连绿）
- [x] eval/ 提升为顶层统一资产（15,682 rename + 三类引用锚定 + Node 工具链修复 + 资产规约 README）
- [x] 测试门禁口径固化（空闲机+CGO=0+失败名集合恒等，见头部）+ 冻结证据 .gitattributes 上移根（审计修复）

## R3 K8s 化（七项逐一验收）

> 历史环境项说明：Win 机 k3s、buildx 双架构推送 `registry:2` 与 Jaeger/Ingress 原方案未在当前环境重建；当前已通过本地三节点 Kind 验证多副本反亲和、HPA、滚动更新、探针、节点 drain、mTLS 与服务可观测端点，Prometheus/Grafana/Langfuse 集群部署与 SLO 按目标环境验收，证据见 [项目收尾验收证据](../evidence/project-closeout-2026-12-20.md)。

- [ ] Win 机 k3s server 就绪；Mac `kubectl get nodes` 双节点（演示时）
- [ ] 全部镜像 buildx 双架构（amd64+arm64）推送 registry:2；无 ImagePullBackOff
- [ ] 无状态服务 ≥2 副本 + Pod 反亲和（`kubectl get pods -o wide` 跨节点分布）
- [ ] HPA：vegeta 压 mall-bff → 副本自动扩容并回缩（`kubectl get hpa -w` 记录曲线）
- [ ] 滚动更新：新版本镜像替换零 5xx（压测中滚动，错误率=0）
- [ ] 探针：就绪未过不入流量；杀进程自动重启
- [ ] Prometheus+Grafana+Jaeger 进集群：Grafana 有商城分域面板；Jaeger 可查 mall-bff→order→billing 链路
- [ ] Ingress 统一入口；节点 drain 演录（Pod 漂移业务不中断）

## R4 秒杀+压测

> 2026-12-05 回填：R4 已合并 main（merge commit `1a15c0cc`，含 20 个提交）。下面逐项按**代码/测试证据**回填勾选；性能验收一项按项目新标准单独说明，不因此放松其余项的证据要求。

- [x] 活动预热脚本：Redis 库存键 = total - sold；DB 计数一致
  - 证据：`seckillctl warmup|end|status` 子命令（`services/mall-seckill/cmd/seckillctl/main.go`）；预热/结束与消费者落库共享活动行 `FOR UPDATE`，End 先关入场、查 pending、再在同一事务查活票据与未完成 outbox（`internal/app`）；`internal/seckill/lua_test.go` 覆盖库存键写入。
- [x] 正确性（业务计数）：**10000 个互不相同的真实已鉴权买家、同一 barrier 释放抢 100 件** → 202=100、409/MALL_40002=9900、其余=0；Redis stock=0、DB kind=3 订单=100、distinct tenant=100、sold_stock=100、outbox quarantine=0
  - 证据：`docs/plans/2026-11-28-R4-压测报告.md`「同一万买家抢100件的真实结果」8 轮表格，业务计数**每轮全部正确**（202=100、售罄=9900、其他/网络错误 0、DB 订单/ticket/unique tenant/sold=100、Redis stock=0、outbox quarantine=0）。
  - 注：严格「同时 10000 在飞」的实测峰值在 9342–10000 之间波动，未与 P99 门槛同轮达成；该项按业务正确性判定，并发峰值证据见下一项的现状说明。
- [x] 失败分支：售罄 MALL_40002、重复 MALL_40003、令牌桶 MALL_40004、未开始/结束 MALL_40001
  - 证据：`pkg/mallerr/codes.go:39-42` 四个错误码定义；`services/mall-seckill/internal/app/service_test.go` 与 `server_test.go` 覆盖各分支。
- [x] 超时回补：mall-order 权威订单创建时间 +15 分钟且未支付才可过期；ticket age 不代替权威 deadline，支付/超时行锁裁决；耐久 restock outbox 回补一次且不释放 buyer。秒杀价格至少 1 分
  - 证据：`internal/consumer` 超时回补循环调 mall-order 权威 `ExpireSeckillOrder` 裁决后才 `status=timeout` + restock outbox；restock Lua 幂等、不清买家标记。压测报告 smoke 段记录了「ticket aged16min 而 authority 未到 deadline 保持 created/stock0；authority aged16min 后 timeout/restock1、buyer 标记留存」。零价在 `internal/app` 预扣前拒绝。
- [x] 对账 job：人为造滞留（停消费者）→ 差异记录 + 保留待核查（不自动回补）
  - 证据：`seckillctl reconcile` 为只读对账；压测报告 smoke 段「仅停私有 consumer 后 pending1/queued、stale_pending 只读对账 SQL/Redis 不变」。
- [x] 压测报告：已落 `docs/plans/2026-11-28-R4-压测报告.md`（8 轮 10000 买家真实数据、逐请求 JSON、before/after 指标）
  - **性能门槛现状（不勾「性能达标」，仅勾「报告已落」）**：按新标准，R4 以「功能完成」为交付口径。旧标准 accepted P99<100ms 在同轮 10000 在飞下 8 轮仅 1 轮达成（83.253ms，wire 峰值 9342），其余 114–547ms。持续 QPS/10min、商品列表 P99、下单 P99、HPA 曲线仍未测，依赖 R3。**不得把单次达标或业务计数正确当作性能验收通过。**
- [x] 显式冲突恢复：`seckillctl resolve-conflict` 生成 kind=3 补偿意图 → worker 回补恰好一次且保留买家标记；未证明/未知事件一律不自动回补
  - 证据：`internal/consumer/compensation_test.go`；README「冲突补偿」一节：只处理 resolve-conflict 生成的 kind=3 意图，按原 pending 快照 compare-delete 回补 1 件、保留买家标记，restocked Set 作稳定标记保证重启后恰好一次。
  - 第二轮竞态修复（并发 End 旧重开、pending 落库交接漏检、outbox 成功收口被并发失败阻断）已随分支合入；生命周期与 outbox 独立静态复审均 APPROVE。

> 已披露、**本波次未修**的三项残留风险见 `services/mall-seckill/README.md`「已知残留风险」：M2 凭证/订单号命名空间共用（无自动恢复）、M3 券序列键无 TTL、M6 pending 查询 1000 键预算悬崖。合入即携带这些限制。

## R5（已随鸿蒙作业取消移除，2026-11-18）

原"鸿蒙 App + 作业四件套"冲刺不再交付；客户端改为 Web 双前端（v0.5）。

## R6 双前端（历史 v0.5 方案，已由当前重建前端替代）

> 当前方案：`apps/customer-web` 与 `apps/operations-web` 已完成登录、购买、商家、运营与分析页面及浏览器 E2E；静态资源由独立镜像与 K8s Deployment 托管，不再采用下方 `web/` 双入口与 `mall-bff go:embed` 路径。证据见 [项目收尾验收证据](../evidence/project-closeout-2026-12-20.md) 与 [本地验收缺口补齐证据](../evidence/local-acceptance-gaps-2026-12-21.md)。以下原始条目保留供追溯。

- [ ] spec 增补：api-contract.md §9 管理端契约冻结（含鉴权方案裁定）
- [ ] web/ 工程（Vue3+Vite+TS 双入口 mall-user/mall-admin）建立，设计系统 tokens 移植
- [ ] mall-bff go:embed 托管前端产物（同 gateway 模式）
- [ ] 用户端页面化全链路：登录→品类/列表（游标翻页+到底提示）→详情→购物车→下单→模拟支付→我的订单→充值包直购
- [ ] 管理端：商品增改/上下架、订单查询/退款处置、秒杀活动创建/启停
- [ ] 冒烟：smoke-r6.sh 覆盖两端关键路径
