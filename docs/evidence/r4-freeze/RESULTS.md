# R4 freeze evidence index

All paths are relative to this directory. Commands were run from the
`feat/r4-freeze` worktree at `642d3125`, against the private project
`my-market-r4-verify` rebuilt from that source (`R4_IMAGE_TAG=642d3125-freeze`).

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
