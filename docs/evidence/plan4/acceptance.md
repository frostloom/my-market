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
| 5 — AI commerce tools + confirmation | done | `services/agent/agent/commerce_tools_test.go`, `commerce_reader_http_test.go`, `commerce_after_sale_test.go`; cross-language `TestAgentCommerceToolsDriveTrade` |
| 6 — Langfuse extension and evaluation | done | `pkg/observability/*_test.go`, `tools/verify/langfuse-eval.py` |
| 7 — Customer/Operations web extraction | done | `pnpm -r test` → 24 unit tests in 2 apps; `apps/browser-e2e` → 8 browser tests in real Chrome |
| 8 — K8s deployability, resilience, security | **done** | `kind-smoke.md`: every workload runs in a real Kind cluster; PDB, HPA, NetworkPolicy and the canary split observed live |
| 9 — observability, HA and DR drills | **partial** | see below |

## Roadmap Final Acceptance (the checklist Task 9 Step 6 names)

| Item | State |
|---|---|
| Responsibilities of Go AI, Go Seckill, Java Commerce, Keycloak, Kafka, RocketMQ, Redis, MySQL, ClickHouse, Langfuse match the design | **met for the online path**; the private verification compose still has no Keycloak wiring, so its Go containers are probed as binaries rather than booted (known limit 9 in the freeze manifest) |
| Customer Web and Operations Web core E2E | **met for the flows the server exposes**: a Playwright suite (`apps/browser-e2e`, 8 tests) drives both apps in real Chrome against the live stack — cart, add, preview on the customer side; application submission, the rendered application row, the operator-gated approval refusal, and analytics on the operations side. Unit suites (24 tests) and both builds pass. The suite's first run found a real defect: the edge answered submission with a bare id while the console decoded an object, so a successful application rendered an em dash. That is fixed, the previously unmapped `approve` endpoint is implemented (operator-gated, version-checked, and it mints the applicant's `OWNER` membership), and `task9-step6-gaps.md` records both. The approval *success* path is not clicked in a browser — the realm requires OTP for `platform-operator`, so a throwaway password-grant user cannot hold the role; it is covered over HTTP instead |
| AI recommend → confirm → cart, AI after-sale, AI product fulfilment via cross-language E2E | **met for all three**: fulfilment via `TestCommerceAsyncGrantsAnAiCredit`; cart-confirmation and after-sale via `TestAgentCommerceToolsDriveTrade -tags e2e_agent_commerce`, which drives the real trade-service with a real Keycloak buyer token (Preview→Confirm adds the line, a token replay is refused, after-sale files a `REQUESTED` request, not a refund). The chat loop does not yet call these tools — `task9-step6-gaps.md` records that |
| Recovery evidence for duplicate messages, broker restart, DB timeout, unknown downstream outcome, pod restart | **met**: `docs/evidence/plan4/chaos/{pod-kill,broker-restart,network-delay}.md` plus the store-level lease tests; ClickHouse pause and Redis stop are also recorded |
| ClickHouse metrics reconcile with MySQL authority within tolerance | **met for `seckill.orders`**: `TestSeckillFactsReconcileWithMySQL -tags e2e_analytics` reserves a unit, waits for the fact through the real sink, and reconciles the cohort against `market.seckill_orders` (no phantom, no loss, price agrees), mutation-checked live. The commerce fact topics have no producer yet, so they cannot be reconciled — `task9-step6-gaps.md` records that |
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

1. **Single-node cluster only.** Task 8 Step 6 was run on a one-node Kind
   cluster (`kind-smoke.md`). mTLS and multi-node behaviour remain unobserved;
   the probes, PDB, HPA, NetworkPolicy and canary behaviour are live.
2. **Browser E2E is scoped to the flows the server exposes.** `apps/browser-e2e`
   drives both apps in real Chrome (8 tests). Approval is exercised to the
   server's 403; its success path and the product draft→submit→review steps are
   covered by the Java suites, not clicked in a browser, and neither app has a
   login page.
3. **ClickHouse/MySQL reconciliation is measured for `seckill.orders` only.**
   The commerce fact topics are named in the bindings but no service writes
   them, so there is nothing to reconcile.
4. **The R4 seckill suite is red** with seven documented policy2/legacy tests at
   the frozen SHA (`docs/evidence/r4-freeze/RESULTS.md`, re-freeze 7863226d).
   That is a pre-existing R4 defect, not introduced by Plan 4, and it is not
   being waved through: it is BLOCKING in the freeze manifest's known_limits.
