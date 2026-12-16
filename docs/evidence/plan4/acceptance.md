# Plan 4 — acceptance status

Written 2026-12-08 at HEAD `820549c1`; the Task 8 rows were revised 2026-12-09
after the Kind smoke. This records what is proven, what is not, and which
exceptions are being claimed. It does not claim a green where there is
one: every line names the evidence file or the command that produced it.

## Tasks

| Task | State | Evidence |
|---|---|---|
| 1 — versioned envelope / Kafka outbox | done | `pkg/analytics/envelope_test.go`, `go test ./pkg/analytics/` |
| 2 — behavior collector | done | `services/analytics/behavior-collector/collector_test.go` |
| 3 — Kafka Connect → ClickHouse raw facts | done | `analytics/connectors/sink_integration_test.go`; `sink_config_test.go` pins that only shared-envelope topics go to `raw_fact` and `seckill.orders` goes to `raw_seckill`; chaos: ClickHouse pause |
| 4 — ClickHouse semantic models + query API | done | `services/analytics/query-api/golden_test.go` |
| 5 — AI commerce tools + confirmation | done | `services/agent/agent/commerce_tools_test.go`, `commerce_reader_http_test.go`, `commerce_after_sale_test.go`; cross-language `TestAgentCommerceToolsDriveTrade` and the live `/portal/chat` tool loop in `docs/evidence/compose-full-chain-e2e-2026-12-15.md` |
| 6 — Langfuse extension and evaluation | done | `pkg/observability/*_test.go`, `tools/verify/langfuse-eval.py` |
| 7 — Customer/Operations web extraction | **done for the server routes; backend route inventory completed 2026-12-15** | `pnpm -r test` → 29 unit tests in 2 apps + 5 in the shared `packages/web`; `apps/browser-e2e` → 8 browser tests in real Chrome. Backend routes now cover auth, after-sale, review, messaging, AI chat, fulfillment and seckill/promotions; a 2026-12-15 follow-up added buyer and merchant after-sale history list/detail routes and tests (`docs/evidence/after-sale-history-routes-2026-12-15.md`). Frontend pages for the expanded backend routes stay outside this backend-only follow-up; see the review ruling below |
| 8 — K8s deployability, resilience, security | **done** | `kind-smoke.md`: every workload runs in a real Kind cluster; PDB, HPA, NetworkPolicy and the canary split observed live; mTLS handshake, rejection and certificate rotation verified in `docs/evidence/mtls-kind-2026-12-15.md` |
| 9 — observability, HA and DR drills | **partial** | see below |

## Roadmap Final Acceptance (the checklist Task 9 Step 6 names)

| Item | State |
|---|---|
| Responsibilities of Go AI, Go Seckill, Java Commerce, Keycloak, Kafka, RocketMQ, Redis, MySQL, ClickHouse, Langfuse match the design | **met for the online path**; the private verification compose still has no Keycloak wiring, so its Go containers are probed as binaries rather than booted (known limit 9 in the freeze manifest) |
| Customer Web and Operations Web core E2E | **met for the flows the server exposes**: a Playwright suite (`apps/browser-e2e`, 8 tests) drives both apps in real Chrome against the live stack — cart, add, preview on the customer side; application submission, the rendered application row, the operator-gated approval refusal, and analytics on the operations side. Unit suites (24 tests) and both builds pass. The suite's first run found a real defect: the edge answered submission with a bare id while the console decoded an object, so a successful application rendered an em dash. That is fixed, the previously unmapped `approve` endpoint is implemented (operator-gated, version-checked, and it mints the applicant's `OWNER` membership), and `task9-step6-gaps.md` records both. The approval *success* path is not clicked in a browser — the realm requires OTP for `platform-operator`, so a throwaway password-grant user cannot hold the role; it is covered over HTTP instead |
| AI recommend → confirm → cart, AI after-sale, AI product fulfilment via cross-language E2E | **met for all three**: fulfilment via `TestCommerceAsyncGrantsAnAiCredit`; cart-confirmation and after-sale via `TestAgentCommerceToolsDriveTrade -tags e2e_agent_commerce`, which drives the real trade-service with a real Keycloak buyer token (Preview→Confirm adds the line, a token replay is refused, after-sale files a `REQUESTED` request, not a refund); `/portal/chat` reaches the real trade tool through `X-Buyer-Authorization` and returns the tool result, see `docs/evidence/compose-full-chain-e2e-2026-12-15.md` |
| Recovery evidence for duplicate messages, broker restart, DB timeout, unknown downstream outcome, pod restart | **met**: `docs/evidence/plan4/chaos/{pod-kill,broker-restart,network-delay}.md` plus the store-level lease tests; ClickHouse pause and Redis stop are also recorded |
| ClickHouse metrics reconcile with MySQL authority within tolerance | **met for `seckill.orders` and ordinary commerce facts**: `TestSeckillFactsReconcileWithMySQL -tags e2e_analytics` covers `market.seckill_orders`; `TestCommerceFactsReconcileWithMySQL`, `TestCouponFactsReconcileWithMySQL`, `TestCouponReleaseFactReconcileWithMySQL` and `TestConversationFactsReconcileWithMySQL -tags e2e_analytics` drive the real Java checkout, payment, AI fulfilment, review/moderation, coupon claim/redeem/release, refund and conversation flows, then require matching counts, unique event ids, amounts/quantities and statuses for `CheckoutConfirmed`, `PaymentSucceeded`, `FulfillmentCompleted`, `RefundSucceeded`, `ReviewSubmitted`, `ReviewModerated`, `CouponClaimed`, `CouponRedeemed`, `CouponReleased`, `ConversationDraftCreated`, `ConversationInitiated` and `ConversationMessageSent`. Evidence: `docs/evidence/commerce-analytics-reconcile-2026-12-15.md`, `docs/evidence/coupon-review-moderation-facts-2026-12-15.md`, `docs/evidence/conversation-analytics-2026-12-15.md`, `docs/evidence/review-fixes-2026-12-16.md`, `docs/evidence/commerce-fact-producers-2026-12-15.md`, `docs/evidence/commerce-fulfillment-fact-2026-12-15.md` |
| K8s probes, HPA, PDB, NetworkPolicy, Secret, backup/restore and alerts tested, with single-node/HA boundaries stated accurately | **met at local Kind scope**: `kind-smoke.md` records a live Kind cluster where every workload is Ready, readiness fails closed on a stopped MySQL, HPA scales 2→6 and back to 2 on real metrics, the PDB refuses an eviction at its floor, NetworkPolicy is verified from both sides by probes, and the canary split measures 10% / 50% / 0% at the ingress. `docs/evidence/mtls-kind-2026-12-15.md` records cert-manager-issued service certificates, live mTLS handshake and rejection on `mall-bff -> mall-goods`, and certificate rotation with zero failed handshakes and no pod restart. `docs/evidence/multinode-perf-2026-12-15.md` adds a three-node Kind cluster (1 control-plane + 2 workers): anti-affinity placement, worker drain with 0 failed requests, HPA 2→4→6→2, 10-minute 8.08M-request product-list load at p99 2.67 ms, checkout at p99 43.9 ms, and rolling restart with 0 failed requests. All nodes share one host, and the statement of boundaries is in that document. Backup/restore has a real drill (restore-drill.md) and alerts/runbooks have a coverage test |
| All branches reviewed before asking for commit/push/merge authorisation | **the independent review ran** (2026-12-09, fresh-context reviewer over the Plan-4 surface). Its Critical/Important findings are fixed and pinned by tests; the rulings and deferred minors are listed below. Nothing is pushed or merged by this pass |

## Task 8 — what exists and what does not

Exists, with tests that read the rendered manifests:

- Service/Deployment, probes, resource requests, non-root and read-only
  filesystem (`deploy/kustomize/base/networkpolicy_test.go`)
- one ServiceAccount per Java workload, `automountServiceAccountToken: false`,
  each Deployment naming its own (`deployability_test.go`); this was claimed in
  the package comment but absent until the review, so it is pinned now
- deny-by-default NetworkPolicy per service, DNS allowed, no inlined secrets
- migration Job with `backoffLimit: 0` and the Spring Boot launcher
- PDB + HPA per deployment, two replicas in the base (`ha_test.go`)
- per-service cert-manager Certificates with one SAN each, both usages, renewal
  before expiry (`components/mtls/certificate_test.go`); the component renders
  in dev/canary/kind overlays and `mall-bff -> mall-goods` enforces mTLS with
  live handshake, rejection and rotation evidence in
  `docs/evidence/mtls-kind-2026-12-15.md`
- canary overlay: separate workload and selector, one weight source, its own
  NetworkPolicy, rollback by setting the weight to zero

Does not exist:

- a multi-node cluster: the smoke is one node, so node-drain behaviour and
  scheduling past one node are not observed
- K8s manifests for the normal-chain Go/AI/analytics workloads now exist in
  `deploy/kustomize/base` (billing, router, agent, behavior-collector,
  mall-goods, mall-order, mall-bff alongside gateway and query-api) and render
  in dev/canary/kind overlays; see
  `docs/evidence/k8s-go-workloads-2026-12-15.md`. Seckill workloads remain
  Compose-only, and the live Kind smoke has not yet been rerun with the full
  dependency set
- mTLS on the remaining service-to-service paths: Certificates for all five
  services are issued by the overlays, while the live listener/client TLS
  enforcement verified so far is the `mall-bff -> mall-goods` gRPC path; other
  services keep application-layer OIDC authorization until their TLS wiring is
  mounted
- the performance gate: the HPAs' scale-up (2→6) and scale-down (6→2) were both
  observed, but no throughput or latency target is claimed

The Kind smoke also found ten deployability defects that the manifest tests did
not catch, each now pinned by a test that was watched failing first:
read-only `/tmp` (workloads and the canary), the missing migration password key,
a connection failure reported as a checksum mismatch, a hardcoded foreign
namespace, the edge receiving no datasource, trade unable to reach the issuer,
unprotected dependency pods, placeholder image tags in the canary overlay, and
trade not admitting the ingress controller. `kind-smoke.md` lists each with its
symptom and test.

## Task 9 — fault matrix

| Drill | Result | Record |
|---|---|---|
| Pod kill | counts identical across SIGKILL, 2.8 s to healthy | `chaos/pod-kill.md` |
| Consumer kill | online path unaffected; rebalance completes; **topic empty, so lag recovery not proven** | `chaos/consumer-kill.md` |
| Broker restart | intents stay PENDING, converge to SENT with the same ids in ~8 s, no duplicate effects or topups | `chaos/broker-restart.md` |
| DB latency | found and fixed the connection-per-call defect; 200 ms RTT now passes the E2E | `chaos/network-delay.md` |
| Redis failover/restart | single node stopped and started; fail-open limiter called out as a trade-off; **failover not tested** | `chaos/redis-restart.md` |
| ClickHouse pause | buyer path passes twice with ClickHouse down | `chaos/clickhouse-pause.md` |
| Langfuse offline | a blackholed receiver cannot block a turn; mutation shown to fail the test | `chaos/langfuse-offline.md` |
| MySQL outage | found the fail-open readiness defect; after the fix readiness 503s in 1 s and recovers in 3 s | `chaos/mysql-outage.md` |

### Alerts

`ops/observability/alerts.yaml` binds every Critical alert to a runbook and
every runbook states RPO/RTO. `tests/chaos/alert_metric_test.go` adds a check
the coverage test could not make: every expression must read a series that
exists — declared in this repository, published by a named exporter, or
Prometheus's own `up`. Two did not:

- `langfuse_exporter_dropped_spans_total` was renamed to
  `agent_langfuse_dropped_total`, the series `pkg/observability` actually
  registers;
- `behavior_collector_dropped_total` was read but never emitted. The collector
  reported drops in its HTTP response and nowhere else, so the alert could
  never fire. The collector now increments the counter on overflow, pinned by
  `TestDroppedEventsReachTheMetricTheAlertReads` (watched failing first; the
  mutation that removes the increment fails it).

The three Kafka/RocketMQ series (`kafka_consumergroup_lag_sum`,
`rocketmq_consumer_backlog`, `rocketmq_dlq_messages_total`) are exporter-owned
and are named in the test as such — they are not emitted by this repository.

### Dashboards

`ops/observability/dashboards/platform.json` is the operations dashboard the
alert set sends an operator to: HTTP error rate and p99 (the two SLO alerts),
in-flight requests, dependency reachability (`up`), Kafka/RocketMQ backlog and
DLQ growth, the Langfuse exporter's drop rate and queue depth, the collector's
drop rate, billing delivery outcomes, and JEV decision counts. It reads only
series the alerts already name.

`tests/chaos/dashboard_test.go` applies the same rule to every panel: each
series must be declared in this repository, published by a named exporter, or
`up`. Both the phantom-series check and the JSON-validity check were
mutation-checked. It is not wired into a Grafana instance in this deployment —
there is no Grafana in the compose stack or the Kustomize base — so this is a
dashboard definition with a test that keeps it honest, not a screenshot of a
running one.

## Exceptions claimed

1. **Kind 节点共享同一台宿主机。** Task 8 Step 6 最初在单节点 Kind 上运行（`kind-smoke.md`），随后在三节点 Kind 上补充了反亲和、节点 drain、HPA 往返、持续负载与滚动更新验证（`docs/evidence/multinode-perf-2026-12-15.md`）。三个节点都在同一台宿主机 Docker 网络中，跨物理机网络延迟与磁盘独立性仍不在已证明范围内；probes、PDB、HPA、NetworkPolicy、canary、mTLS 与多节点调度行为均为实测。
2. **Browser E2E is scoped to the flows the server exposes.** `apps/browser-e2e`
   drives both apps in real Chrome (8 tests). Approval is exercised to the
   server's 403; its success path and the product draft→submit→review steps are
   covered by the Java suites, not clicked in a browser, and neither app has a
   login page.
3. **ClickHouse/MySQL reconciliation covers seckill and ordinary commerce facts.**
   `TestSeckillFactsReconcileWithMySQL` reconciles `seckill.orders`; the
   `TestCommerceFactsReconcileWithMySQL`, `TestCouponFactsReconcileWithMySQL`,
   `TestCouponReleaseFactReconcileWithMySQL` and
   `TestConversationFactsReconcileWithMySQL` tests reconcile the trade, review,
   marketing, conversation fact and conversation behavior streams against MySQL
   through the real Kafka→Connect→ClickHouse chain. See
   `docs/evidence/review-fixes-2026-12-16.md` and
   `docs/evidence/commerce-analytics-reconcile-2026-12-15.md`.
4. **The freeze manifest remains historical.** At the frozen SHA it records
   seven policy2/legacy failures. Those failures were resolved in source on
   2026-12-12 by making legacy return typed not-ready and defer policy2 create
   intents for the managed worker; the full seckill suite now passes. The
   manifest is not being rewritten from a dirty worktree, so it still names the
   old limit until the next clean collected re-freeze. See
   [policy2 resolution](../r4-freeze/policy2-resolution-2026-12-12.md).

## 2026-12-15 updates

- **Java is the default ordinary-commerce entry.** Compose now defaults
  `mall-bff`'s `COMMERCE_ENTRY` to `java`; an empty value also selects Java,
  explicit `go` is the rollback, and unknown values stop startup. Trade's
  `BILLING_TARGET` / `BILLING_CONTROL_TOKEN` now default to the same-stack
  Billing endpoint and shared control-plane token so CREDIT and subscription
  fulfilment reach Billing. See
  `docs/evidence/commerce-default-cutover-2026-12-15.md`. The live Compose
  parity, Java API, async outbox, agent tool, chat loop and mock
  payment/shipping rerun is recorded in
  `docs/evidence/compose-full-chain-e2e-2026-12-15.md`.
- **Commerce fact producers are implemented** for the catalog-defined trade,
  marketing and review events; see
  `docs/evidence/commerce-fact-producers-2026-12-15.md`. Live
  ClickHouse↔MySQL reconciliation for those topics remains unverified.
- **Normal-chain Go/AI/analytics K8s workloads are declared** with Secrets,
  NetworkPolicies, PDBs and HPAs; dev/canary/kind overlays render 12 Deployments
  and 12 NetworkPolicies. See
  `docs/evidence/k8s-go-workloads-2026-12-15.md`. Live Kind rollout of the added
  workloads remains unverified.

## 2026-12-16 review fixes

- 2026-12-15 评审问题的修复与回归记录见
  `docs/evidence/review-fixes-2026-12-16.md`：压测唯一 ID 竞态、分析事件校验覆盖、
  Trade 商品名 Core 只读 seam、Edge Outbox 配置注入、条件更新共享助手、RocketMQ
  初始化重试、售后历史响应去重、mTLS 注释以及 Connect 初始化 PUT 请求体修复。
- 本地 Compose 真实链路追加对账了 `CouponReleased`、`ReviewModerated`、
  `ConversationDraftCreated`、`ConversationInitiated` 与
  `ConversationMessageSent`；其余 mTLS 路径与单节点本地栈边界保持原状。

## Merging with PR #3 — what the merge changed

This branch was built alongside `worktree-analytics-connect-fix` (PR #3, the
three frontends and the route expansion) and both touched the merchant vertical
and `packages/web`. The merge resolved them in PR #3's favour wherever it was
newer and internally consistent, and re-applied this branch's orthogonal work:

- **The merchant vertical is PR #3's.** Approval moved into
  `MerchantApplicationRepository.approve` — one transaction over the status
  flip, the merchant, the shop and the owner's membership — and the console
  became a queue plus product review. This branch's competing row-returning
  controller and service-side membership grant were dropped rather than
  re-applied: PR #3 already covers both, transactionally.
- **`packages/web` is PR #3's.** The shared HTTP layer, its tests and the
  no-duplicate-client guard came from PR #3; this branch's `HttpClient` base
  class was removed, since PR #3's apps subclass nothing and the guard pins that
  neither app declares its own transport.
- **The Hikari pool is this branch's.** PR #3's `MerchantConfiguration` had gone
  back to `DriverManagerDataSource`; the merge keeps the pooled datasource (and
  its comment) that `7863226d` introduced.
- **The browser harness and its suite were rewritten against PR #3's UI.** The
  console has no `<h1>`, its queue read is operators-only, and the customer
  checkout component loads on mount — so both harnesses now mount the real
  component only after "应用令牌" is clicked, and every typed method the page
  drives is re-declared against the token-carrying transport (the parent's
  methods call `request()` directly, so overriding only `get`/`post` left them
  unauthenticated).
- **The suite found one real console defect**, now fixed and pinned:
  `loadQueue` marked the queue loaded even when the read was refused, so a 403
  rendered "暂无待审核申请" beside the error — telling an operator without the
  role that nothing was waiting. `merchant.spec.ts` now asserts the empty state
  is absent on a refusal; it was watched failing first.

Re-verified after the merge: Gradle `build` for commerce-core and edge; the four
web suites (9 + 24 + 91 + 74); both typechecks; all three production builds
(harness still excluded); 8 browser tests in real Chrome against the rebuilt
live stack; `go build`/`go vet`; `make verify-platform-plans` (150 tests, 26
docs). `tools/paired-live` fails identically on `origin/main`'s own tip and is
pre-existing.

## Independent review — findings, fixes, rulings

A fresh-context reviewer read the whole Plan-4 surface (not only the last
commits) on 2026-12-09. This section records what each finding turned out to
be, what now pins it, and the two places where the code stands unchanged and
why. Tests named here were watched failing before the fix unless the entry
says otherwise.

**Fixed, with the test that pins it:**

1. **The order read tools could never succeed.** `HTTPCommerceReader.Order`
   decoded trade's `long orderId` into a Go `string`, so `GetOrder` and
   `GetAfterSale` (which delegates) failed on every real order.
   `TestHTTPReaderReadsTheOrderTheServerSends` speaks the server's actual
   shape.
2. **The cart preview misdescribed the write and confirm ignored a moved
   cart.** The preview said "set quantity to N" while trade adds;
   `TestPreviewDescribesTheWriteAsAnAddition`. Confirm now re-reads the cart
   version after redeeming the token; `TestConfirmRefusesWhenTheCartMovedSinceThePreview`.
3. **`errors.tolerance: none` with no dead-letter queue.** One malformed record
   would have stopped a sink task permanently — the failure mode the
   `raw_seckill` fix had just cleared. Both connector configs now name a DLQ
   topic, the compose `kafka-init` creates them, and
   `TestABadRecordIsQuarantinedInsteadOfStoppingTheSink` plus
   `TestTheQuarantineTopicIsProvisioned` pin it. Applied to the running
   connectors, which stayed RUNNING and kept reconciling.
4. **No ServiceAccount per workload.** Three now exist with
   `automountServiceAccountToken: false`, each Deployment names its own, and
   `TestEveryDeploymentUsesItsOwnServiceAccount` reads the rendered manifests.
5. **The analytics browser test could not fail.** `.catch(() => {})` swallowed
   the assertion. Rewritten to require a new output line that is not the
   previous step's; re-mutated and it now bites.
6. **The reconcile compared mismatched cohorts.** ClickHouse was bounded by
   `today() - 1`, MySQL by all time. Both sides now share one lookback
   (`MARKET_E2E_RECONCILE_LOOKBACK`, default 24 h), the ClickHouse bound is the
   fact's own `created_ms`, and the live run was re-executed and
   mutation-checked (deleting the fact fails it).
7. **The query API's window compared RFC3339Nano strings.** `occurred_at` is
   stored with fractional seconds; the API formatted the bound as RFC3339, and
   `.` sorts before `Z`, so boundary events were misclassified. The bound is now
   RFC3339Nano.
8. **Dimensioned queries returned ungrouped scalars.** Grouping needs a
   per-metric projection the models do not have. `Query` now refuses
   `dimensions` with `ErrDimensionsNotSupported` (HTTP 501) instead of echoing
   a breakdown it did not compute; `TestADimensionedQueryIsRefusedRatherThanMisreported`.
9. **The Langfuse redaction contract guarded a helper nothing called.** The
   real tool spans recorded their input through the general mask list, not the
   closed allowlist. `Operation.Commerce` is now the only way a commerce
   attribute reaches a span, and
   `TestCommerceToolSpanCarriesOnlyAllowlistedIdentifiers` reads the exported
   span (it caught an allowlisted key carrying a phone number when the value
   check was removed).
10. **The collector held its lock across a broker write.** A Kafka outage made
    every concurrent request wait out kafka-go's retries instead of buffering.
    `TestCollectorDoesNotMakeOneRequestWaitOnAnothersKafkaWrite` holds one
    write open and requires the next request to return promptly; the publish
    path no longer waits, and the single-writer rule keeps the buffer's order.
11. **The browser harness shipped in the production bundle.** Both Vite
    configs now include it only when `VITE_BROWSER_HARNESS=1`; the build-entry
    tests pin both directions and a production build was checked to contain
    only `index.html`.
12. **The two apps carried two hand-written HTTP layers.** `packages/web`
    now owns the base-URL join, the error decoding and the 204 case; both
    clients use it, with their own wire types on top. Its own tests pin the
    behaviours that were previously duplicated.

**Rulings — the code stands unchanged, and why:**

- **The chat loop does not call the commerce tools.** `NewCommerceRuntime`
  exists and the tool layer is proven cross-language, but `/chat`
  authenticates with a tenant API key and forwards that same header as the
  bearer. Wiring the tools into `llmLoop` without a separate channel for the
  buyer's Keycloak token would send a tenant key to trade (always 401), and
  parking a buyer write in the shared `pendingAction` needs a session field
  the current state does not have. Plan Task 5 binds the tool contract and the
  cross-language E2E, not the chat transport; the runtime's package comment
  and `task9-step6-gaps.md` say so. Cost if wrong: the AI cart/after-sale
  flows are reachable only through the tool API, not through a chat message.
- **Task 7's route inventory was partial at the 2026-12-09 review; backend
  routes completed 2026-12-15.** At review time the apps rendered the verticals
  the server exposed (customer checkout + welfare; operations onboarding +
  product + analytics), and auth, after-sale, review, messaging, AI chat,
  fulfillment and promotions had suites without HTTP routes, so the plan's Step
  4 was met "for every backend domain with a server route" and the Task 7 row
  said so. Backend controllers now cover those domains; the 2026-12-15
  follow-up added buyer `/api/me/after-sales` and merchant
  `/api/shops/{shopId}/after-sales` list/detail routes with subject/shop
  scoping, membership checks and MySQL persistence tests. Frontend pages for
  these expanded backend routes stay outside this backend-only follow-up.
- **The materialized Plan-4 ledger no longer passes its own gate.** It was
  valid at its own commit (`8a30fcac`, checked in a detached worktree) and is
  bound to the freeze `bfebf821`. Product commits after it changed R4-owned
  files (`.gitignore`, `README.md`, compose, the Kustomize base, …), and a
  later re-freeze at `e9e89d16` predates those changes, so the ledger's census
  drifts from the tree. Re-pointing `r4_base_sha` by hand would certify an
  unverified tree; the correct path is the next collected re-freeze
  (`tools/freeze-r4` on a clean tree with observed results). Until then the
  plan is an execution record, not a live preflight. The R4 contract itself
  holds: `654ba52f` and `e9e89d16` are ancestors, and all 24 `.sql`/`.proto`
  files at `654ba52f` are byte-identical at HEAD — pinned now by
  `tests/chaos/r4_freeze_test.go`.

## The R4 policy2 red tests — historical decision and resolution

### Resolution (2026-12-12)

The test contract was selected as authoritative and the legacy boundary now
implements it:

- timeout/sync report `ErrPolicyNotReady` and continue past the blocked cursor;
- the legacy create pass returns due policy2 rows so they can be durably
  deferred for 30 seconds and surfaced as not-ready;
- the managed worker still consumes policy2 through `PullManagedCreate`.

The nine focused tests pass under `-race -count=2`, and the final full
`go test ./services/mall-seckill/... -count=1` passes. Exact commands and the
remaining re-freeze boundary are recorded in
[policy2-resolution-2026-12-12.md](../r4-freeze/policy2-resolution-2026-12-12.md).

The text below is the earlier 2026-12-10 decision record and is retained as the
reason the frozen manifest was not silently edited.

Re-run on the private verification MySQL (`127.0.0.1:23307`, the
`my-market-r4-verify` stack's own schema, ownership marker verified) with the
store package unchanged since the freeze `e9e89d16`:

```
SECKILL_TEST_MYSQL_DSN=... go test ./services/mall-seckill/internal/store/ \
    ./services/mall-seckill/internal/consumer/ -count=1

--- FAIL: TestTask6b2bFix1LegacyLoopsRefuseManagedActivity   (missing, legacy)
--- FAIL: TestTask6b2bFix2CompletePolicy2RefusedByLegacy
--- FAIL: TestTask3IntentGuardIdentityAndCursorProgress      (policy2, missing_nonlegacy)
--- FAIL: TestTask3Policy2NeverUsesLegacyTimeout
--- FAIL: TestTask3Fix1PolicyDeferralMakesLegacyPagesFair
--- FAIL: TestTask3Fix1PolicyDeferralSQLFailureRollsBack
--- FAIL: TestTask3Policy2OutboxDoesNotCallLegacyAuthority
```

Exactly the seven the freeze manifest names — no more, no fewer. Everything
else in both packages passes (the store suite took 6 min; the consumer suite 65 s).

### What the failures actually are

Every one is the same disagreement, and both sides of it landed in the same
commit `53e89aea`:

- **The tests assert the legacy timeout/sync loops return `ErrPolicyNotReady`
  when they meet a policy2 ticket.** They are contract tests for the design in
  the Plan 3 ledger: a managed ticket is the managed worker's, and the legacy
  loop must say so rather than skip it.
- **The code instead skips policy2 silently** — `timeout.go:146-152` does
  `scan.after = row.ID; continue` on `ErrPolicyNotReady` — and `PullOutbox`
  (`outbox.go:103`) excludes policy2 rows from the legacy loop entirely.

Neither behaviour is obviously wrong. Skipping is *quieter* (no permanent error
logged every pass); returning `ErrPolicyNotReady` is *louder* and lets a caller
distinguish "nothing to do" from "not mine". The code chose quiet; the tests
chose loud.

### Why this is accepted rather than fixed here

Fixing it means changing the legacy timeout/sync/outbox paths — R4 business
logic in a frozen package (`services/mall-seckill/internal/store/`, byte-identical
since `e9e89d16`). The R4 freeze rule is explicit: never rewrite R4 business
logic to make tests pass, and never fake a re-freeze. Changing the code to
satisfy the tests would also change the behaviour the frozen manifest
describes, which is exactly the drift the freeze exists to detect.

Changing the *tests* to match the code is not available either: they are part
of the frozen census, and editing them to go green would be the same
certification of an unverified tree by a different route.

So the seven are recorded as a **frozen-baseline defect, accepted with cause**,
and remain BLOCKING in `docs/evidence/r4-freeze/manifest.json`'s `known_limits`
where the next collected re-freeze will carry them forward. They are not
"waved through": the re-freeze gate that would otherwise pass the seckill suite
still fails on them, by design.

**Cost if wrong:** the legacy loop silently skips a managed ticket instead of
signalling it. If a future caller relied on `ErrPolicyNotReady` to route a
managed ticket to the managed worker, that routing does not exist — the managed
worker finds the ticket through its own scan, not through the legacy loop's
error. The behaviour is correct for the deployed shape (managed worker scans
independently) but the contract the tests describe is not the one the code
implements.

**What would close it:** a decision on which behaviour is authoritative, made
outside the freeze, followed by a collected re-freeze that records the chosen
behaviour and its tests together. That is the next freeze's job, not this
pass's.


## Addendum 2026-12-15 — closed gaps

- **Task 4 dimensioned queries**: `services/analytics/query-api` now groups
  every declared dimension and returns `groups`; the former 501 refusal is
  covered by `TestDimensionedQueryGroupsByRequestedDimensions`,
  `TestEveryDeclaredDimensionHasAGroupedProjection`, and
  `TestHandlerAnswersDimensionedQuery`. See
  `docs/evidence/query-api-dimensions-2026-12-15.md`.
- **Task 5 chat loop**: `/chat` now wires the commerce tools through a separate
  `X-Buyer-Authorization` buyer-token header, stores the one-time
  `ConfirmationToken` in `pendingAction`, and keeps preview/confirm state shared
  across requests. `HTTPCommerceReader.Coupons` reads trade `/api/me/coupons`.
  See `docs/evidence/agent-commerce-chat-2026-12-15.md`. The cross-language live
  stack E2E now runs through `/portal/chat`: gateway forwards both headers,
  agent calls trade with the buyer JWT, and the coupon tool result returns in
  the reply; see `docs/evidence/compose-full-chain-e2e-2026-12-15.md`.
- **Commerce fact producers**: implemented on 2026-12-15 for
  `commerce.trade.facts.v1` (`CheckoutConfirmed`, `PaymentSucceeded`,
  `RefundSucceeded`), `commerce.marketing.facts.v1` (`CouponClaimed`,
  `CouponRedeemed`) and `commerce.review.facts.v1` (`ReviewSubmitted`),
  written transactionally through `analytics_outbox` and relayed by
  trade-service; live Kafka→ClickHouse reconciliation remains unmeasured. See
  `docs/evidence/commerce-fact-producers-2026-12-15.md`.
- **FulfillmentCompleted producer**: Trade now writes `FulfillmentCompleted`
  to `commerce.trade.facts.v1` in the transaction that delivers the last
  deliverable unit of a fulfillment group (AI/subscription delivery or physical
  receipt confirmation), one fact per merchant order, excluding cancelled/failed
  units. See `docs/evidence/commerce-fulfillment-fact-2026-12-15.md`.
- **Live commerce reconciliation**: `kafka-init` now escapes its topic loop
  variable (`$$t`) so every topic and DLQ exists; the real Compose analytics stack
  reconciles `CheckoutConfirmed`, `PaymentSucceeded`, `FulfillmentCompleted`,
  `RefundSucceeded`, `ReviewSubmitted`, `CouponClaimed` and `CouponRedeemed`
  against MySQL through Kafka Connect and ClickHouse. See
  `docs/evidence/commerce-analytics-reconcile-2026-12-15.md`.
- **Compose full-chain E2E**: the live Compose stack reran parity, Java commerce
  API, async outbox/AI credit, agent commerce tools, `/portal/chat` commerce tool
  loop, and mock payment/shipping/refund channels against the Java default entry.
  See `docs/evidence/compose-full-chain-e2e-2026-12-15.md`.
- **Full Kind smoke**: a fresh single-node Kind cluster ran all 12 normal-chain
  application Deployments plus 9 dependency Deployments; every workload became
  Ready, all four initialization Jobs completed, live readiness/OIDC/dependency
  connectivity checks passed, and all 12 HPAs reported real CPU metrics. See
  `docs/evidence/kind-full-smoke-2026-12-15.md`.
- **mTLS handshake and rotation**: `components/mtls` is wired into dev/canary/kind;
  cert-manager issued five service Certificates in the live Kind namespace, and
  `mall-bff -> mall-goods` gRPC traffic enforces mutual TLS. Verified a valid
  service identity handshake, rejection of wrong identity / wrong server name /
  missing or expired / untrusted certificates, continued application-layer token
  and audience enforcement, and live certificate rotation with zero failed
  handshakes and no pod restart. See `docs/evidence/mtls-kind-2026-12-15.md`.
- **R4 clean-tree re-freeze**: `tools/freeze-r4` regenerated the manifest from
  clean HEAD `2281bf55` and fresh private verification evidence under
  `docs/evidence/r4-freeze/refreeze-2281bf55/`. The owned order suite, seckill
  suite, Go tests, private image builds, RocketMQ bridge, order-worker ACK probe
  and platform plan gate pass; `r4_verify_suite.py` exits 1 only from its
  shared-schema launcher input in `mall-order`, recorded in the manifest
  `known_limits`. See `docs/evidence/r4-freeze/RESULTS.md`.
- **多节点与性能门槛**: 三节点 Kind（1 control-plane + 2 worker）完成 12 个应用
  Deployment 与 9 个依赖 Deployment 的调度，所有多副本 Deployment 带 hostname
  反亲和并有渲染测试固定；节点 drain 期间 75 秒列表负载 834,688 请求 0 失败；
  10 分钟商品列表负载 8,084,512 请求 0 失败、p99 2.67 ms，HPA 按 2→4→6→2
  往返；下单 60 秒 6,035 请求 0 失败、p99 43.9 ms；滚动重启 trade-service 期间
  670,687 请求 0 失败。本轮还修复了 Trade 下单压测暴露的 JVM 堆比例、RocketMQ
  只读日志目录、producer 构建退避与 Kind RocketMQ 初始化竞争。详见
  `docs/evidence/multinode-perf-2026-12-15.md` 与
  `docs/evidence/multinode-2026-12-15/`。
- **对话分析事件入口**: 新增 `commerce.messaging.facts.v1` 契约、ClickHouse
  facts sink 路由与 compose topic；`JdbcMessagingStore` 在草稿创建与开启事务内
  写入 `ConversationDraftCreated`/`ConversationInitiated`，回放不重复、失败一起
  回滚；behavior-collector 接受仅含元数据的 `ConversationMessageSent` 并按
  `conversation_id` 分区，正文等额外字段被拒绝。详见
  `docs/evidence/conversation-analytics-2026-12-15.md`。
- **优惠券释放与评价审核事实**: `analytics/contracts/event-catalog.yaml` 与质量
  规则补齐 `CouponReleased`、`ReviewModerated`；`JdbcCouponStore.release` 在释放
  事务内写 `CouponReleased`（`AVAILABLE`/`EXPIRED`），`JdbcReviewStore.moveStatus`
  在版本条件更新事务内写 `ReviewModerated`（`PUBLISHED`/`HIDDEN`/`REJECTED`/
  `REMOVED`），重放与过期版本不写事实，Outbox 失败回滚业务状态。详见
  `docs/evidence/coupon-review-moderation-facts-2026-12-15.md`。
- **售后历史后端路由**: 补齐 `GET /api/me/after-sales`、
  `GET /api/me/after-sales/{requestId}`、`GET /api/shops/{shopId}/after-sales`、
  `GET /api/shops/{shopId}/after-sales/{requestId}`。买家按已验证 subject 读取，
  商家按 `ShopPermission.VIEW_ORDERS` 校验成员身份；列表返回全部状态、按创建时间
  倒序并限制 1..500 行，越权或不存在返回 404，商品名通过 `commerce.product`
  只读关联获取。Controller、MockMvc 路由与真实 MySQL 持久化测试通过；前端页面
  不在此次后端路由范围。详见
  `docs/evidence/after-sale-history-routes-2026-12-15.md`。
