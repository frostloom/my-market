# Fault drill: Langfuse offline

**Constraint under test** (Plan 4 Global Constraints): the observability stack
must not block online business. A Langfuse that stops answering may cost trace
visibility; it must not slow a model response.

## Setup

- HEAD `30fc631d`. This dev stack's agent runs with `AGENT_LANGFUSE_ENABLED`
  unset, so the live deployment has no Langfuse exporter at all — a live drill
  here would prove nothing. The constraint is exercised where it actually runs:
  the exporter in `pkg/observability`, which is what a Langfuse-enabled
  deployment uses.
- Receiver: `httptest` server that accepts the OTLP request and never answers,
  i.e. a blackholed Langfuse (a refused port fails faster and proves less).
- Export deadline 2 s; the turn is recorded against a 500 ms budget.

## Test: `TestAnUnresponsiveLangfuseDoesNotBlockTheTurn`

```
recording a turn (start turn, one span, end turn): < 500 ms  → PASS
ForceFlush: error "telemetry export failed"                  → the failure is visible
observer stats: Failed > 0 (or a non-empty queue)            → the failure is recorded
```

Mutation check — moving the export onto the request path
(`p.OnEnd` calling `p.export(...)` synchronously):

```
recording a turn took 4.001 s with an unresponsive receiver; the export is on the request path  → FAIL
```

So the test does detect the defect it exists for: with the export on the request
path the same turn blocks for the whole export deadline, twice (once per span).

## What this does not prove

- No live agent turn was measured against a stopped Langfuse: the dev agent has
  the exporter switched off, so there is no path to blackhole. The unit-level
  proof covers the exporter; the agent's wiring is a one-line call into it.
- Trace completeness during an outage is not claimed. The exporter drops what it
  cannot send (`RetryConfig{Enabled: false}`), which is the intended trade-off
  for an online path, and `export_ack_test.go` characterises the failure
  diagnostics for timeouts, 503s, closed connections and malformed responses.
- No SLO for trace loss is stated.

## RPO / RTO for this drill

- RPO: traces produced during the outage are lost — they are telemetry, not
  business records; the business rows are in MySQL.
- RTO: none needed; the exporter reconnects on the next batch after Langfuse
  returns.
