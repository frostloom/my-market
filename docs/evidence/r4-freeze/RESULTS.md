# R4 freeze evidence index

All paths are relative to this directory. Commands were run from the
`feat/r4-freeze` worktree at `642d3125`, against the private project
`my-market-r4-verify` rebuilt from that source (`R4_IMAGE_TAG=642d3125-freeze`).

## Re-freeze at 5f96b0e7

Plan 2 moved the contracts (`proto/mall/v1` → `contracts/proto/commerce`,
`services/mall-gen` → `gen/go`) and wired realm service tokens through
mall-bff/mall-goods/mall-order/mall-seckill. That touched 89 tracked R4-owned
files and deleted 13, so the `8203d480` manifest could no longer validate any
plan — the gate compares every frozen file against both the git object and the
working tree. Per the R4 plan ("只有 R4-owned 路径 Hash 漂移才停止并重新冻结"),
this is a re-freeze, not a defect.

The re-freeze re-ran the four checks that need no private infrastructure at
the new HEAD and left the rest as clearly-labelled carry-over evidence:

| File | What it is | Where it ran |
|---|---|---|
| `freeze-r4-tests-at-refreeze.log` | `go test ./tools/freeze-r4` — exit 0 | 5f96b0e7 |
| `go-tests-at-refreeze.log` | bff/goods/seckill-app/libs/pkg — exit 0, 10 packages | 5f96b0e7 |
| `build-at-refreeze.log` | `CGO_ENABLED=0 go build ./...` — exit 0 | 5f96b0e7 |
| `verify-platform-plans-at-refreeze.log` | `make verify-platform-plans` — 199 tests, 26 docs | 5f96b0e7 |

The stack boot, deploy, order-worker, RocketMQ bridge, suite, owned-schema and
smoke evidence still describes `642d3125`; the private stack's env file was
lost with the deleted worktree, so it was not re-run. Each of those entries in
`observed-results.json` now says so instead of claiming the product trees are
byte-identical — they are not.

| File | What it is |
|---|---|
| `freeze-r4-tests.log` | `go test ./tools/freeze-r4` — 12 PASS |
| `stack-boot.log` | private stack boot, 12 containers healthy |
| `deploy-rocketmq.log` | selective RocketMQ app deploy (build + init + groups) |
| `order-worker-2.log` | real NORMAL MQ → independent worker → ACK, proven 2/2 |
| `rocketmq-bridge-2.log` | policy1 diagnostic bridge, PASS |
| `verify-suite.log` | `scripts/r4_verify_suite.py` — exit 1 (see below) |
| `verify-mall-seckill-order.log` | owned-schema rerun of mall-seckill + mall-order — exit 1 |
| `smoke-r4.log` | `scripts/smoke-r4.sh` — exit 1 (MALL_40001) |
| `build.log` | `CGO_ENABLED=0 go build ./...` — exit 0 |
| `verify-platform-plans.log` | `make verify-platform-plans` — exit 0 |
| `rocketmq-topics.txt`, `rocketmq-groups.txt` | live broker topic/group listings |
| `observed-results.json` | the input the manifest is built from |

## Not green — read before trusting the manifest

`verify-suite.log` exits 1 for two separate reasons:

1. **111 tests refuse the schema.** The script still exports
   `MARKET_MYSQL_DSN=.../market`; the owned-schema guard `t.Fatalf`s rather than
   skipping. That is the guard working, not a business failure.
2. **7 real failures**, reproduced by rerunning the same packages on an owned
   random schema (`verify-mall-seckill-order.log`), and **also reproduced in a
   detached worktree at merge commit `53e89aea`** — so they are not drift from
   later main commits:
   - `TestTask3IntentGuardIdentityAndCursorProgress/policy2`
   - `TestTask3IntentGuardIdentityAndCursorProgress/missing_nonlegacy`
   - `TestTask3Policy2NeverUsesLegacyTimeout`
   - `TestTask6b2bFix1LegacyLoopsRefuseManagedActivity/{missing,legacy}`
   - `TestTask6b2bFix2CompletePolicy2RefusedByLegacy`
   - `TestTask3Fix1PolicyDeferralMakesLegacyPagesFair`
   - `TestTask3Fix1PolicyDeferralSQLFailureRollsBack`
   - `TestTask3Policy2OutboxDoesNotCallLegacyAuthority`

   Cause: the legacy timeout/sync loops **skip** policy2 tickets silently and
   `PullOutbox` filters policy2 out of the legacy loop, while the tests added in
   the same commit assert `ErrPolicyNotReady` is returned (plan §92/§94). CI's
   mall job never listed `./services/mall-seckill/...`, so the merge landed with
   this package red.

`smoke-r4.sh` exits 1 with `MALL_40001`: it seeds legacy policy0 activities while
the deployed runtime has `SECKILL_MANAGED_INGRESS=on`, which only admits managed
policy2 sources. The smoke was not re-run with ingress off, so the legacy HTTP
path is unverified at this runtime.

`rocketmq-bridge-2.log` passed only after stopping the deployed seckill consumer:
both use group `mall_seckill_persist_v2`, so the deployed consumer claimed the
probe message first and durably isolated it as a policy1 diagnostic. That is
correct behaviour, but it means the probe must own the group while it runs.

## Re-freeze at 84465eb9 (2026-12-08)

Plan 3 added product files — the analytics ClickHouse migrations and models,
`deploy/compose/commerce-init.sql`, the Java commerce Flyway set, and
`contracts/proto/commerce/seckill/reservation.proto` — so the `5f96b0e7`
manifest no longer covered the census. `tools/freeze-r4` was re-run from a
clean worktree at `84465eb9`; that commit only adds evidence, so the product
tree is the same one the probes below exercised.

| File | What it is | Where it ran |
|---|---|---|
| `freeze-r4-tests-refreeze2.log` | `go test ./tools/freeze-r4` — exit 0 | 84465eb9 |
| `build-refreeze2.log` | `CGO_ENABLED=0 go build ./...` — exit 0 | 84465eb9 |
| `go-tests-refreeze2.log` | bff/goods/seckill-app/libs/pkg — exit 0, 19 packages | 84465eb9 |
| `owned-order-schema-refreeze2.log` | `go test ./services/mall-order/` on an owned schema — exit 0 | 84465eb9 |
| `seckill-app-refreeze2.log` | `go test ./services/mall-seckill/` — exit 0 | 84465eb9 |
| `order-worker-4.log`, `order-worker-5.log` | `r4_verify_order_worker.py freeze9` / `freeze10` — exit 0 twice, all eight PROOF lines, ACK index 2/2 | 84465eb9 |
| `refreeze2/` | the raw probe JSON logs, ACK indices and drain manifests behind those two passes | 84465eb9 |
| `rocketmq-bridge-3.log`, `rocketmq-bridge-3.jsonlog` | `r4_verify_rocketmq_bridge.py freeze3` — exit 0 | ebb4d3ef |
| `seckill-suite-serial.log` | `go test ./services/mall-seckill/...` — exit 1 | 84465eb9 |
| `verify-suite-refreeze2.log` | `r4_verify_suite.py` — exit 1 | 84465eb9 |
| `verify-platform-plans-refreeze2.log` | `make verify-platform-plans` — 150 tests, 26 docs | 84465eb9 |

The order-worker probe was the blocker for this re-freeze and is worth
recording: it authenticated correctly but the worker never consumed a
delivered message. The cause was not the consumer. Docker's VM disk had
filled to 97%, and the broker refuses sends while its store is above the
water mark — the relay logged only "retained for retry". Reclaiming 61 GB
of rebuildable build cache made the probe pass on the next run and again on
a repeat.

Still not green, and why:

1. `seckill-suite-serial.log` exits 1. The five packages that do not need
   private SQL pass. `internal/store` and `internal/consumer` fail with
   `ownership marker unavailable`, `invalid connection` and MySQL i/o
   timeouts, and the store package also hit the 10-minute package timeout —
   the private MySQL times out under load on this host. The documented seven
   policy2/legacy failures are neither confirmed nor cleared by this run.
2. `verify-suite-refreeze2.log` exits 1. The unchanged launcher still
   exports `MARKET_MYSQL_DSN=.../market`, so owned-schema guards `t.Fatalf`
   instead of skipping; `pkg/importguard` also hit its 600s package timeout
   under the same load.
3. `rocketmq-bridge-3.log` ran at `ebb4d3ef`, not at `84465eb9`:
   `git diff ebb4d3ef..HEAD -- services/mall-seckill pkg/mallmq` is empty, so
   the code under test is identical, but two attempts to re-run it at HEAD
   stalled inside the private RocketMQ init container while the host load
   average was above 50. They were discarded rather than recorded.
4. The private compose file has no Keycloak wiring, so its Go app
   containers cannot pass the inbound OIDC interceptor. The re-freeze builds
   and inspects those images but does not boot them; the order-worker and
   bridge probes run the binaries directly and do not depend on that wiring.

## Re-freeze at a0db8377 (2026-12-08)

The Plan 4 work added product files (`deploy/docker/rocketmq-local.Dockerfile`,
the commerce packaging tests, `tests/e2e/commerce_ai_fulfillment_test.go`) and
edited several R4-owned ones, so the `bfebf821` manifest no longer covered the
census. `tools/freeze-r4` was re-run from a clean worktree at `a0db8377`; that
commit only adds evidence, so the product tree is the one the runs below
exercised.

| File | What it is | Where it ran |
|---|---|---|
| `freeze-r4-tests-refreeze3.log` | `go test ./tools/freeze-r4` — exit 0 | a0db8377 |
| `build-refreeze3.log` | `CGO_ENABLED=0 go build ./...` — exit 0 | a0db8377 |
| `go-tests-refreeze3.log` | bff/goods/seckill-app/libs/pkg — exit 0, 19 packages | a0db8377 |
| `owned-order-schema-refreeze3.log` | `scripts/run-order-tests.sh` (CI_SCHEMA_DOCKER=1) on an owned schema — exit 0 | a0db8377 |
| `seckill-suite-serial-refreeze3.log` | `go test ./services/mall-seckill/...` — exit 0, all 7 packages | a0db8377 |
| `order-worker-6.log` | `r4_verify_order_worker.py refreeze3` — exit 0, all eight PROOF lines, ACK index 2/2 | a0db8377 |
| `refreeze3/` | the raw probe JSON, ACK index, drain manifest and init log behind that pass | a0db8377 |
| `verify-suite-refreeze3.log` | `r4_verify_suite.py` — exit 1 (see below) | a0db8377 |
| `verify-platform-plans-refreeze3.log` | `make verify-platform-plans` — 150 tests, 26 docs | a0db8377 |

What changed from the `bfebf821` re-freeze, and why:

1. **The seckill suite is green.** `go test ./services/mall-seckill/...` passed
   all seven packages, including `internal/store` (61.8 s) and
   `internal/consumer` (3.0 s). The previous red was the private MySQL timing
   out under a host load above 15, not an assertion. This is the first freeze
   where the whole seckill package tree passes at the frozen SHA.
2. **The verify suite reproduced three of the seven documented failures.**
   `TestTask3Fix1PolicyDeferralMakesLegacyPagesFair`,
   `TestTask3Fix1PolicyDeferralSQLFailureRollsBack` and
   `TestTask3Policy2OutboxDoesNotCallLegacyAuthority` failed in
   `internal/consumer` inside the launcher, while the same three passed in the
   serial package run at the same SHA. The difference is the launcher's
   shared-schema `MARKET_MYSQL_DSN` and the concurrency it creates, not the
   code. The other four documented failures did not appear in either run.
3. **mall-order inside the launcher fails on its guard, not its logic.**
   `new task tests require parent-owned disposable order schema` — the same
   package passes through `scripts/run-order-tests.sh`, whose whole purpose is
   to give it an owned schema. The launcher still has not been fixed; that
   remains a known limit rather than a cleared one.
4. **The order-worker probe ran at this HEAD**, not carried over, and produced
   all eight PROOF lines with the independent ACK index matching 2/2.
5. **The RocketMQ bridge still ran at `ebb4d3ef`.** `git diff ebb4d3ef..a0db8377
   -- services/mall-seckill pkg/mallmq` is empty, so the product code under
   test is byte-identical, but the command was not re-executed at this SHA and
   the evidence entry says so.

Still not green, unchanged in kind:

- `r4_verify_suite.py` exits 1 for the two launcher reasons above. It is not a
  business verdict either way.
- The seven policy2/legacy failures remain BLOCKING in `known_limits`. Three
  reproduce, four do not, and no code changed between the runs that would
  explain the difference — the launcher's schema and load do.
- The private compose still has no Keycloak wiring, so its Go app containers
  cannot boot; the probes run the binaries directly.
- The performance gate is still not claimed, and the deployment is still single
  broker, arm64, plaintext proxy.

## Re-freeze at 7863226d (2026-12-08)

Plan 4's fault matrix changed R4-owned files again — `HealthController`,
`TradeConfiguration`, `MerchantConfiguration` and `tests/e2e/commerce_api_test.go`
— so the `348f09f6` manifest no longer covered the census and the materializer
refused HEAD with `R4-owned hash drift`. `tools/freeze-r4` was re-run from this
tree; this section's commit only adds evidence, so the product tree is the one
the runs below exercised.

| File | What it is | Where it ran |
|---|---|---|
| `freeze-r4-tests-refreeze4.log` | `go test ./tools/freeze-r4` — exit 0 | 7863226d |
| `build-refreeze4.log` | `CGO_ENABLED=0 go build ./...` — exit 0 (empty log) | 7863226d |
| `go-tests-refreeze4.log` | bff/goods/seckill-app/libs/pkg — exit 0, 19 packages | 7863226d |
| `owned-order-schema-refreeze4.log` | `scripts/run-order-tests.sh` (CI_SCHEMA_DOCKER=1) on an owned schema — exit 0 | 7863226d |
| `seckill-suite-serial-refreeze4.log` | `go test ./services/mall-seckill/...` — **exit 1** | 7863226d |
| `order-worker-7.log` | `r4_verify_order_worker.py refreeze4` — exit 0, all eight PROOF lines, ACK index 2/2 | 7863226d |
| `refreeze4/` | the raw probe JSON, ACK index, drain manifest and verify log behind that pass | 7863226d |
| `rocketmq-bridge-4.log` | `r4_verify_rocketmq_bridge.py freeze4` — exit 0 | 7863226d |
| `verify-suite-refreeze4.log` | `r4_verify_suite.py` — exit 1 (see below) | 7863226d |
| `verify-platform-plans-refreeze4.log` | `make verify-platform-plans` — 150 tests, 26 docs | 7863226d |

What changed from the `a0db8377` re-freeze, and why:

1. **The RocketMQ bridge now ran at this HEAD.** The previous freeze carried it
   over from `ebb4d3ef` because two attempts stalled in the private init
   container. `freeze4` completed at 7863226d, so that carry-over is gone.
2. **The seckill suite is red again, and the reason is now precise.** It ran
   serially on the private MySQL (port 23307, owned schema
   `market_rmq_order_ddc0b32aa45ee4c72e90ac65be606a87`) instead of the dev
   MySQL. Five of seven packages pass. `internal/consumer` and `internal/store`
   fail with **exactly the seven documented policy2/legacy tests** — no more, no
   fewer — which turns the previous freeze's "three reproduce, four do not" into
   a confirmation: on a private database at the frozen SHA, all seven fail.
   The previous green was therefore a property of the dev host, not of the code.
3. **`owned-order-schema-refreeze4.log` used the dev MySQL.** No host `mysql`
   client is installed, so the script went through the compose container. The
   guard it exercises is the owned-schema name, which is the same on either
   server.
4. **`verify-suite-refreeze4.log` fails for the two launcher reasons plus the
   seven**: `MARKET_MYSQL_DSN` still points at `market`, so mall-order's Task6b1
   fixtures `t.Fatalf` on the owned-schema guard (8 failures), and the seckill
   consumer/store packages reproduce the seven. It is not a business verdict
   either way, but it is now consistent with the serial run rather than
   contradicting it.

Still not green, unchanged in kind:

- The seven policy2/legacy tests remain BLOCKING in `known_limits`; they are
  the code's behaviour at this SHA on a private database.
- The launcher's shared-schema DSN is still unfixed.
- The private compose still has no Keycloak wiring, so its Go app containers
  cannot boot; the probes run the binaries directly.
- The performance gate is still not claimed, and the deployment is still single
  broker, arm64, plaintext proxy.

## Re-freeze at 2281bf55 (2026-12-15)

Commits after `cb710efa` changed R4-owned files (order and reservation protos,
Flyway V7/V14-V18 migrations, mTLS library and Kustomize component wiring), so
the `69bf9e9f` manifest no longer covered the census. `tools/freeze-r4` was run
from a clean tree at `2281bf55`; the evidence and observed results are committed
first, then the manifest records that evidence commit as `git_sha`.

| File under `refreeze-2281bf55/` | What it is | Where it ran |
|---|---|---|
| `freeze-r4-tests.log` | `go test ./tools/freeze-r4 -count=1` — exit 0 | 2281bf55 |
| `build.log` | `CGO_ENABLED=0 go build ./...` — exit 0 (empty) | 2281bf55 |
| `go-tests.log` | bff/goods/seckill-app/libs/pkg — exit 0, includes `libs/go/mtls` | 2281bf55 |
| `order-tests-20261215-211329.jsonlog`, `order-tests.log` | `scripts/run-order-tests.sh` (`CI_SCHEMA_DOCKER=1`) on owned schema — exit 0, schema dropped | 2281bf55 |
| `seckill-suite.log` | `go test ./services/mall-seckill/...` — exit 0, all seven packages pass | 2281bf55 |
| `r4-verify-suite.log` | `scripts/r4_verify_suite.py` — exit 1 (see below) | 2281bf55 |
| `rocketmq-bridge-init.log`, `rocketmq-bridge-probe.jsonlog`, `rocketmq-bridge.log` | `scripts/r4_verify_rocketmq_bridge.py 2281bf55c` — exit 0 | 2281bf55 |
| `order-worker-*` | `scripts/r4_verify_order_worker.py 2281bf55d` — exit 0, ACK index 2/2 | 2281bf55 |
| `verify-platform-plans.log` | `make verify-platform-plans` — 151 tests, 26 documents | 2281bf55 |
| `image-digests.txt`, `kafka-topics.txt`, `rocketmq-topics-raw.txt` | fresh private image digests (`2281bf55-refreeze`) and observed broker topics | private stack |

What changed from the `cb710efa` re-freeze, and why:

1. **The seckill suite is green again.** All seven packages pass on private
   MySQL with owned per-test schemas; `internal/store` took 385.548s and
   `internal/consumer` 52.057s. The seven policy2/legacy tests no longer fail.
2. **The owned-schema order suite passes** on disposable schema
   `market_rmq_order_46ed5a08456f3f6589bcae93293f308c` and drops it after the
   run; the fresh `2281bf55-refreeze` images cover all nine private services.
3. **The RocketMQ bridge ran fresh at this HEAD** after recreating the private
   RocketMQ volumes and init roles. The reused broker volume carried a stale
   unacked diagnostic retry message that made the first two attempts fail; fresh
   volumes cleared it and `2281bf55c` passed with policy1 diagnostic-only
   boundaries intact.
4. **The order-worker probe ran fresh at this HEAD** and passed with two
   matched ACK-index entries, zero pending/failed outbox rows, and preserved
   schema `market_rmq_worker_59e6ecaa8874ed8712b6d02883f38308`.
5. **`r4_verify_suite.py` remains exit 1 for launcher input.** It points
   `MARKET_MYSQL_DSN` at shared `market`, so `mall-order` records 154
   owned-schema guard failures (99 TaskX fixtures plus 55 new task guards) and
   2 shared-seed cart assertions because goods 113 is already marked seckill.
   Every `mall-seckill` package, plus `mall-bff`, `tools/seckill-loadtest`,
   `tools/internal/r4verify` and `pkg/importguard`, passes. The owned-schema
   order suite is the order verdict.

Still not green, unchanged in kind:

- The performance gate is still not claimed, and the multi-node/HPA
  verification is tracked in Part 6.
- The private compose still has no Keycloak wiring, so its Go app containers
  cannot boot; the MQ probes run the binaries directly while the Compose
  full-chain and Kind suites cover full application boot.
- The private deployment remains single broker, arm64 and plaintext proxy; the
  order-worker probe uses a fake funds authority.
