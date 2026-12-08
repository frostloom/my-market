# Fault drill: ClickHouse paused

**Constraint under test** (Plan 4 Global Constraints): ClickHouse is not on the
online business path. A ClickHouse outage may make reports stale; it must not
block payment, refunds, fulfilment or model responses.

## Setup

- Dev stack `my-market`, HEAD `f5e2bff1` (post re-freeze).
- `docker stop my-market-clickhouse-1` — the container is down, its data volume
  untouched. `docker ps` shows no clickhouse container.
- Kafka and Kafka Connect are left running, so the sink is genuinely failing to
  write rather than being shut down cleanly.

## What ran

`go test -tags e2e_commerce ./tests/e2e/ -run TestCommerceApi -count=2 -v`

The buyer path: add to cart → checkout → begin payment → signed provider
callback → order `PAID` → after-sale `REQUESTED`, twice in a row.

## Result

```
--- PASS: TestCommerceApi (0.34s)
--- PASS: TestCommerceApi (0.32s)
```

Both runs passed with ClickHouse down. The Java trade service, MySQL, the
payment callback and the after-sale path do not touch ClickHouse, and the E2E
proves it at the HTTP level rather than by reading configuration.

## What this does not prove

- The Connect sink's behaviour during the outage was not asserted here; its
  replay semantics are covered separately by
  `analytics/connectors/tests/test_sink_integration.py` (offset replay keeps
  the FINAL count stable).
- Report staleness is not quantified: no freshness SLO is claimed for the
  paused period.
- Recovery was verified by restarting the container and confirming health, not
  by watching the backlog drain.

## Recovery

`docker start my-market-clickhouse-1`; the container returns healthy and the
`sink_integration` checks pass again (seven PASS lines, run separately).
