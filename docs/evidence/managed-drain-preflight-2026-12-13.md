# Managed drain preflight: 2026-12-13

This records the read-only gate added for the Go-managed → Java-authority
handover. The worktree was based on `a3cc57f1`.

## Gate behavior

`seckillctl managed-drain` uses this exact readiness rule:

```text
managed ingress is off
AND unfinished managed policy2 create outbox rows = 0
AND S tickets in queued or pending_payment = 0
```

The outbox query is `kind=1`, `status IN (1,3)`, with
`payload.policy_version=2`. The ticket query is `voucher_no LIKE 'S%'` with
status `queued` or `pending_payment`. Both counts are read by one SQL statement.

Exit codes are `0` for ready, `1` for not ready, and `2` for an invalid ingress,
SQL/configuration/read failure, close failure, malformed command arguments, or
output failure. A failed read does not emit success-shaped counts.

## Commands and observed results

Commands were run from the repository root. The managed MySQL fixture was the
private `my-market-r4-verify` instance; its credentials were loaded from the
ignored env file and are not recorded here.

| Command | Observed result |
|---|---|
| `go test ./services/mall-seckill/cmd/seckillctl -run TestManagedDrain -count=1` | PASS |
| `go test ./services/mall-seckill/internal/store -run TestManagedDrainCountsOnlyManagedWork -count=1` | PASS against disposable MySQL |
| `go test ./services/mall-seckill/... -count=1` | PASS, including `internal/store` in 390.726s |
| `SECKILL_MANAGED_INGRESS=off seckillctl managed-drain` against the local `market` schema | exit `0` |
| the same command with `SECKILL_MANAGED_INGRESS=on` | exit `1`, no SQL blockers, `"ready":false` |

The local `market` preflight emitted:

```json
{"managed_ingress":"off","unfinished_outbox":0,"pending_tickets":0,"ready":true}
```

The disposable store test deliberately inserted both blockers and both classes
of non-blocking legacy/finished work. It proved the gate reports
`unfinished_outbox=2` and `pending_tickets=2` when only the two managed blockers
exist; legacy policy1 outbox, done policy2 outbox, `M` pending tickets and paid
`S` tickets are excluded.

## Limits

- The local `market` schema had no in-flight managed work, so its `ready=true`
  proves the query and runtime configuration on real data, not a production
  drain under load.
- The command does not flip any switch, stop a consumer or mutate SQL. The
  operator still performs the switch sequence in `docs/runbooks/commerce-cutover.md`.
- Redis is intentionally not opened: the gate answers the SQL handover question
  only. It does not claim that unrelated Redis indexes or old Kafka groups are
  empty.
