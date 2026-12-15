# Task 9 Step 6 — the three remaining gaps

Written 2026-12-09. Task 9 Step 6 named three gaps that the Task 8 evidence left
open; this records what was done for each, what the live runs proved, and what
is still not proven. It is written against the running dev stack (18 healthy
containers: MySQL, Redis, Kafka, Keycloak, ClickHouse, Kafka Connect, and the
Go/Java services), not against fixtures.

## 1. ClickHouse ↔ MySQL reconciliation

**The gap**: `golden_test.go` pins the query *semantics* against fixture rows it
inserts itself, so it never sees what a real producer writes. No live
reconciliation between ClickHouse and MySQL was recorded.

### A live defect this exposed

The deployed `analytics-facts-sink` subscribed to `seckill.orders` and routed it
to `analytics.raw_fact`. But `seckill.orders`' only real producer — Go
mall-seckill — writes the frozen `ReservationEventV2` (`voucher`,
`activity_id`, `created_ms`, …), which has **no `occurred_at` and no shared
envelope**. `raw_fact` derives its partition date from
`parseDateTimeBestEffort(occurred_at)`. One real record therefore failed the
task permanently:

```
Code: 41. DB::Exception: Cannot read DateTime: neither Date nor Time was
parsed successfully: while executing
'FUNCTION parseDateTimeBestEffort(occurred_at)'
```

Both sink tasks went `FAILED` and the offset stopped advancing. This was
reproduced twice: on a disposable probe topic, and again when a genuine
reservation (`M20261209070425000001`) reached the deployed connector.

### The fix

`seckill.orders` gets its own table, `analytics.raw_seckill`, whose columns are
the frozen payload's columns. The facts sink routes the topic there; the
shared-envelope `commerce.*` topics stay on `raw_fact`. The frozen Go producer
and the frozen topic are untouched.

- `analytics/clickhouse/migrations/0003_raw_seckill.sql` — the table and a
  `v_seckill_daily` view.
- `analytics/connectors/clickhouse-sink.json` — `seckill.orders=raw_seckill`.
- `deploy/compose/docker-compose.yml` — the migration is mounted for initdb.
- `analytics/connectors/sink_config_test.go` — pins that no non-`commerce.*`
  topic maps to `raw_fact`, that `seckill.orders` maps to `raw_seckill`, and
  that the table carries every frozen field. Each was watched failing first;
  reverting the map and dropping a column each fail their test.

### The live run

`tests/e2e/analytics_reconcile_test.go` (`-tags e2e_analytics`) reserves one
unit through the real BFF, waits for the fact to reach ClickHouse through the
real sink, then reconciles the whole activity cohort:

- every ClickHouse fact has a MySQL `market.seckill_orders` voucher (no
  phantom);
- every MySQL voucher has a ClickHouse fact (no loss);
- the fact's `price_cent` equals the activity's `seckill_price_cent`.

Against activity 1345 (fresh, one reservation):

```
reconciled 1 ClickHouse fact(s) against 1 MySQL voucher(s) for activity 1345
--- PASS: TestSeckillFactsReconcileWithMySQL (3.04s)
```

Mutation-checked live:

- a phantom row inserted into ClickHouse → `ClickHouse has 1 fact(s) MySQL does
  not: [M20261209000000000999]` → FAIL;
- the real fact deleted → `the reserved voucher never reached ClickHouse` →
  FAIL.

### What this does not prove

- **Only `seckill.orders` has a real producer.** No Java or Go code writes
  `commerce.trade.facts.v1`, `commerce.marketing.facts.v1` or
  `commerce.review.facts.v1`; the Java trade outbox emits RocketMQ tasks
  (`commerce_trade_tasks_v1`), not Kafka facts. Those three topics are named in
  `contracts/bindings/kafka.yaml` but have no writer, so reconciliation for
  them cannot run — the fix here is the one that makes the topic that *does*
  have a producer ingestible.
- **One row per cohort.** The live run reserves a single unit; it shows the
  pipeline and the reconcile logic agree, not that they agree under load.

## 2. AI recommend → confirm → cart, and AI after-sale, cross-language

**The gap**: `commerce_tools.go` had the confirmation-token mechanism and unit
tests, but `CommerceTools` was constructed **only in tests**. No process built a
`CommerceReader`, so the two flows could not happen in the real stack.

### What was added

- `services/agent/agent/commerce_reader_http.go` — `HTTPCommerceReader`, the
  runtime adapter to trade-service. It sends the caller's verified bearer (the
  Keycloak `sub`, never the AI `tenant_id`, per
  `docs/specs/identity-workspace-model.md`), maps the cart command to trade's
  `AddLineRequest` field names (`skuId`/`productId`/`shopId`), and fails closed
  on any non-2xx.
- `services/agent/agent/commerce_tools.go` — `AfterSaleCommand` and the
  `PreviewAfterSaleRequest`/`ConfirmAfterSaleRequest` pair. The token now binds
  any command shape, so after-sale gets the same single-use, subject-bound,
  command-bound guarantees as the cart.
- `services/agent/agent/commerce_runtime.go` — the per-request runtime; it is
  enabled only when the deployment opts in and the caller supplies a bearer, so
  a workspace key cannot act as a buyer.

Tests (all watched failing first): `commerce_reader_http_test.go` (bearer
present, subject never in the body, exact field names, fail-closed on 403,
no decision/refund method), `commerce_after_sale_test.go` (preview→confirm,
line/reason binding, single use, operation id required). The field-name test is
the one that matters: sending `sku`/`product`/`shop` makes trade decode nulls
and add a **zero-price line**, and the first E2E run passed on the cart
*version* while doing exactly that. The E2E now asserts the **line**
(sku + quantity), and the field names are pinned.

### The live run

`tests/e2e/agent_commerce_tools_test.go` (`-tags e2e_agent_commerce`) drives the
real trade-service with a real Keycloak buyer token:

```
filed after-sale request 15 against line 246
--- PASS: TestAgentCommerceToolsDriveTrade (0.04s)
```

It adds a catalog product through Preview→Confirm and asserts the cart line
grew, replays the token and asserts the second confirm is refused, then files
an after-sale against a paid line and gets a request id. The after-sale row in
MySQL is `REQUESTED` with `after_sale_refund` still empty — it created a
request, not a refund.

### What this does not prove

- **The chat loop does not yet call these tools.** `NewCommerceRuntime` exists
  and is tested, but `chat.go`'s dialogue loop still routes only the billing
  toolbox. Wiring it into the LLM's tool list is a follow-up, not part of this
  pass; the E2E proves the tool layer and trade agree, not that a chat message
  reaches them.
- **Coupons are not served by trade.** `Coupons` returns a named error rather
  than an empty list: the coupon tables are the edge's, and the read is not
  exposed there yet.

## 3. Browser E2E for Customer Web and Operations Web

**The gap**: 22 unit tests and two builds; no browser ever loaded either app.

### What was added

`apps/browser-e2e` — a Playwright suite (system Chrome, pinned
`@playwright/test` 1.65.2) with two harness pages, one per app. A harness mounts
the app's **real** modules (`CheckoutFlow`, `MerchantConsole`, `ApiClient`,
`OperationsApi`, the welfare module) against the real API; the only difference
from production is that the page carries the bearer in a field instead of
relying on a reverse proxy. Each harness is a Vite entry compiled with the same
config as the app, so the modules under test are the modules the app uses; the
production build includes it only when `VITE_BROWSER_HARNESS=1` (see the
post-review corrections below), and the suite runs it from the dev server.

`globalSetup` mints the buyer token once per run (five-minute tokens do not
outlive a suite), writing it to a private temp file the workers read — because
Playwright's global setup runs in its own process.

### The live run

```
✓ customer: the page loads and the harness is the app, not a stub
✓ customer: the cart loads through the app client with the buyer bearer
✓ customer: adding a line changes the cart the app renders
✓ customer: a checkout preview comes back through the app client
✓ operations: the console is the app, not a stub
✓ operations: submitting an application reaches the edge and returns an id
✓ operations: the analytics read reaches the query API and returns the reviewed shape
✓ operations: approving without a platform role is refused and shown
8 passed
```

Mutation-checked: removing the `Authorization` header from the harness client
fails the three customer tests that touch the API and leaves the render-only
test passing.

### What this does not prove, and one defect it found

- **The operations console's later steps have no server.** `MerchantConsole`'s
  approve → draft → review flow calls
  `POST /api/merchants/applications/:id/approve`, which no controller maps:
  `MerchantApplicationService.approve` exists in commerce-core but is not
  exposed. A click on "通过审核" gets a 404. The suite proves the step that
  exists (submission) and accepts the edge's "already has a pending
  application" refusal as the server working; it does not claim the approval
  flow works, because it does not.
- **The analytics read is same-origin only.** The ops dev proxy forwards `/api`
  to the edge; the query API lives at `/v1/metrics`, which is not proxied, so
  the analytics test asserts the page reports its outcome (result or a named
  error), not a specific metric value. Wiring `/v1` into the proxy or the
  deployment is a follow-up.
- **No login page is exercised.** Neither app has one; the harness supplies the
  token directly. A test of the sign-in redirect is not possible until the apps
  have a login route.

### The browser suite's first real find: submission rendered nothing

The first run of the suite was not green. The console rendered `—` after a
successful submission: the edge answered `POST /api/merchants/applications`
with a **bare application id**, while the console decodes a
`MerchantApplication` object (`applicationId`, `status`, `version`) and shows
its status. A bare id decodes to an object of undefined fields, so the screen
showed an em dash and no approve button — and the earlier test had only passed
because its assertion accepted the duplicate-application *refusal* text.

Fixed test-first, and this is the point of the suite: no unit test could see
it, because both sides were internally consistent with their own fake.

- The edge now returns the stored row (`MerchantApplicationController`), with
  `theCreatedApplicationIsReturnedInFull` watched failing first (the body was
  `java.lang.Integer`, not an object).
- The console's id fields are `number`, matching the JSON the server sends
  (`apps/operations-web/src/shared/api.ts`); two client tests pin the decoded
  shape and the approve route.
- `approve` was in fact unmapped, as recorded above. It is now implemented
  (`POST /api/merchants/applications/{id}/approve`), operator-gated from the
  verified principal's realm roles, version-checked, and it writes the
  applicant's `OWNER` membership in the same approval — without that row the
  console's next step (draft a product) is refused by `shop_membership`.
  `approvingRequiresAPlatformOperator` and `anOperatorApprovesAtTheVersionItRead`
  were watched failing first (404, then a hardcoded version); the membership
  grant was watched failing first in `MerchantApplicationServiceTest`.

Live on the rebuilt edge:

```
approve-as-customer=403
{"error":{"code":"FORBIDDEN","message":"… is not a platform operator"}}
apply=201
{"applicationId":5,"shopName":"验证店-1615","contactPhone":"13800000001","status":"PENDING","version":1}
```

and the browser suite is now **8 passed**, including a test that clicks the
console's real 通过审核 button and asserts the rendered 403.

Still not claimed: the approve *success* path is not clicked in a browser. The
realm requires OTP for `platform-operator`, so a password-granted throwaway
user cannot hold the role; the success path is covered over HTTP by
`anOperatorApprovesAtTheVersionItRead`, and product draft/submit/review remain
covered by the Java suites rather than the browser.

## Verification run

| Check | Result |
|---|---|
| `go test ./analytics/connectors/` | ok |
| `go test ./services/agent/...` | ok (5 packages) |
| `go test ./deploy/...` | ok (compose, kustomize base, mtls) |
| `go test ./tools/freeze-r4/` | ok |
| `go vet -tags 'e2e_analytics e2e_agent_commerce' ./tests/e2e/` | clean |
| `pnpm -r --filter customer-web --filter operations-web test` | 24 tests, plus 5 in `packages/web` |
| `pnpm -r --filter customer-web --filter operations-web build` | both built |
| `pnpm --dir apps/browser-e2e test` (with the stack up) | 8 passed |
| `make verify-platform-plans` | 150 tests, 26 docs |
| R4 freeze (`e9e89d16` ancestor; `tools/freeze-r4`) | intact |

`tools/buildcheck` `TestGoModuleIsSingle` still fails on a second `go.mod`
under the user's untracked `.claude/worktrees/analytics-connect-fix/` — that is
the user's own worktree, not this pass.

## Post-review corrections (2026-12-09)

The independent review found that some of what this document first recorded
was true of the tool layer but not of the running system, and that one live
run's cohort was measured differently on the two sides. Corrected here rather
than left to the stronger claim:

- **The reconciliation cohort.** Both sides now use one lookback
  (`MARKET_E2E_RECONCILE_LOOKBACK`, default 24 h), and the ClickHouse side is
  bounded by the fact's own `created_ms` instead of `today() - 1`. Re-run live
  against activity 1436: `reconciled 1 ClickHouse fact(s) against 1 MySQL
  voucher(s)`; deleting the fact from ClickHouse then fails the test with
  `the reserved voucher never reached ClickHouse`, which is the loss path
  working.
- **The browser suite is 8 tests**, not 7. The earlier run predates the
  approve-refusal and analytics tests; `operations.spec.ts` now also asserts
  the approval refusal is the server's 403 and that the analytics read writes
  an outcome the page can show (and it fails when the button does nothing).
- **The harness is no longer in the production bundle.** Both Vite builds
  include it only with `VITE_BROWSER_HARNESS=1`; a default build contains only
  `index.html`. The Playwright suite runs it from the dev server.
- **`NewCommerceRuntime` still has no caller.** The chat loop is not wired to
  the commerce tools; the reasons and the cost are recorded in
  `acceptance.md` under "Rulings".


## Addendum 2026-12-15

- The chat loop gap in section 2 is closed: buyer tokens use
  `X-Buyer-Authorization`, `pendingAction` carries the `ConfirmationToken`, and
  `/chat` executes the read tools and preview/confirm write tools. Coupons are
  read from trade `/api/me/coupons`. See
  `docs/evidence/agent-commerce-chat-2026-12-15.md`.
- Dimensioned Query API queries are implemented for all catalogue metrics; see
  `docs/evidence/query-api-dimensions-2026-12-15.md`.
- Section 1's commerce fact topic producer gap is closed in code:
  `CheckoutConfirmed`, `PaymentSucceeded`, `RefundSucceeded`,
  `CouponClaimed`, `CouponRedeemed` and `ReviewSubmitted` are written to
  `analytics_outbox` in the same MySQL transaction as their business state and
  relayed to the three commerce fact topics by trade-service when
  `COMMERCE_ANALYTICS_KAFKA_BROKERS` is configured. Live Kafka→ClickHouse
  reconciliation for these topics has not been run yet; see
  `docs/evidence/commerce-fact-producers-2026-12-15.md`.
