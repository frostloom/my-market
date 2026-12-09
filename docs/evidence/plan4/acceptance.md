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
| 3 — Kafka Connect → ClickHouse raw facts | done | `analytics/connectors/sink_integration_test.go`; chaos: ClickHouse pause |
| 4 — ClickHouse semantic models + query API | done | `services/analytics/query-api/golden_test.go` |
| 5 — AI commerce tools + confirmation | done | `services/agent/agent/commerce_tools_test.go` |
| 6 — Langfuse extension and evaluation | done | `pkg/observability/*_test.go`, `tools/verify/langfuse-eval.py` |
| 7 — Customer/Operations web extraction | done | `pnpm -r test` → 22 tests in 2 apps; `apps/*/src/**/*.spec.ts` |
| 8 — K8s deployability, resilience, security | **done** | `kind-smoke.md`: every workload runs in a real Kind cluster; PDB, HPA, NetworkPolicy and the canary split observed live |
| 9 — observability, HA and DR drills | **partial** | see below |

## Roadmap Final Acceptance (the checklist Task 9 Step 6 names)

| Item | State |
|---|---|
| Responsibilities of Go AI, Go Seckill, Java Commerce, Keycloak, Kafka, RocketMQ, Redis, MySQL, ClickHouse, Langfuse match the design | **met for the online path**; the private verification compose still has no Keycloak wiring, so its Go containers are probed as binaries rather than booted (known limit 9 in the freeze manifest) |
| Customer Web and Operations Web core E2E | **partially met**: unit-level suites pass (22 tests) and both apps build; no Playwright suite and no browser E2E exists, so this is *not* met in the sense the roadmap means |
| AI recommend → confirm → cart, AI after-sale, AI product fulfilment via cross-language E2E | **met for fulfilment**: `TestCommerceAsyncGrantsAnAiCredit -count=2` passes against the live stack (task DELIVERED, one effect, one Billing topup). Cart-confirmation and after-sale are covered at unit level in `commerce_tools_test.go`, not by a cross-language E2E |
| Recovery evidence for duplicate messages, broker restart, DB timeout, unknown downstream outcome, pod restart | **met**: `docs/evidence/plan4/chaos/{pod-kill,broker-restart,network-delay}.md` plus the store-level lease tests; ClickHouse pause and Redis stop are also recorded |
| ClickHouse metrics reconcile with MySQL authority within tolerance | **not met in this pass**: the golden tests pin the query semantics against fixture data; no live reconciliation run between ClickHouse and MySQL is recorded here |
| K8s probes, HPA, PDB, NetworkPolicy, Secret, backup/restore and alerts tested, with single-node/HA boundaries stated accurately | **met at single-node scope**: `kind-smoke.md` records a live Kind cluster where every workload is Ready, readiness fails closed on a stopped MySQL, HPA scales 2→6 and back to 2 on real metrics, the PDB refuses an eviction at its floor, NetworkPolicy is verified from both sides by probes, and the canary split measures 10% / 50% / 0% at the ingress. Single-node boundaries and what is not proven are stated there. Backup/restore has a real drill (restore-drill.md) and alerts/runbooks have a coverage test |
| All branches reviewed before asking for commit/push/merge authorisation | not applicable yet — work is on `main` locally, nothing pushed by this pass |

## Task 8 — what exists and what does not

Exists, with tests that read the rendered manifests:

- Service/Deployment/ServiceAccount, probes, resource requests, non-root and
  read-only filesystem (`deploy/kustomize/base/networkpolicy_test.go`)
- deny-by-default NetworkPolicy per service, DNS allowed, no inlined secrets
- migration Job with `backoffLimit: 0` and the Spring Boot launcher
- PDB + HPA per deployment, two replicas in the base (`ha_test.go`)
- per-service cert-manager Certificates with one SAN each, both usages, renewal
  before expiry (`components/mtls/certificate_test.go`)
- canary overlay: separate workload and selector, one weight source, its own
  NetworkPolicy, rollback by setting the weight to zero

Does not exist:

- a multi-node cluster: the smoke is one node, so node-drain behaviour and
  scheduling past one node are not observed
- mTLS handshake or certificate rotation: the `components/mtls` Certificates are
  not in either overlay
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

## Exceptions claimed

1. **Single-node cluster only.** Task 8 Step 6 was run on a one-node Kind
   cluster (`kind-smoke.md`). mTLS and multi-node behaviour remain unobserved;
   the probes, PDB, HPA, NetworkPolicy and canary behaviour are live.
2. **No browser E2E.** Task 7's Playwright suites do not exist; the apps have
   unit suites and build, and that is what is claimed.
3. **ClickHouse/MySQL reconciliation** is not measured live.
4. **The R4 seckill suite is red** with seven documented policy2/legacy tests at
   the frozen SHA (`docs/evidence/r4-freeze/RESULTS.md`, re-freeze 7863226d).
   That is a pre-existing R4 defect, not introduced by Plan 4, and it is not
   being waved through: it is BLOCKING in the freeze manifest's known_limits.
