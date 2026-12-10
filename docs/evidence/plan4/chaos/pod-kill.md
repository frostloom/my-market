# Fault drill: pod kill

**Constraint under test**: a killed trade-service must come back without manual
repair, and no in-flight work may be lost or double-applied. The row is the
authority, so a killed process is a pause, not a loss.

## Setup

- Dev stack `my-market`, HEAD `30fc631d`.
- Before: `outbox_event` 28 SENT; `fulfillment_task` 8 DELIVERED, 1 FAILED,
  15 READY.
- `docker kill my-market-trade-service-1` (SIGKILL — no graceful shutdown, no
  chance to finish a sweep), then `docker compose up -d --no-deps trade-service`.

## Observed

```
kill                  → container gone, no shutdown log
start                 → Started TradeApplication in 2.767 s
/health/readiness     → 200 {"status":"UP","datasource":"reachable"}
after: outbox 28 SENT; tasks 8 DELIVERED / 1 FAILED / 15 READY
```

Every count is identical to the pre-kill state: nothing was lost, and nothing
was applied twice. `READY` tasks stayed READY with their `next_run_at` intact,
so the fulfilment sweep picks them up on its own schedule — the wake-up message
is an optimisation, not the recovery mechanism.

The only errors in the new container's log are three `Connection refused`
stack traces from the readiness probe's first attempts, during the ~1 s window
before MySQL's DNS name resolved inside the new container. They are the probe
doing its job, not a defect.

`docker inspect` reports `RestartCount=0` because the container was recreated
rather than restarted by Docker; the restart policy path (`unless-stopped`) was
not what was exercised.

## What this does not prove

- A kill **during** an external Billing call was not exercised here. That path
  is covered at the store level by `FulfillmentWorkerPersistenceTest`
  (`aCrashedWorkersUnitIsDueAgainAfterItsLeaseExpires`): an expired lease puts
  the unit back in the sweep, and the same `FulfillmentRef` makes the retry
  idempotent on Billing's side.
- Kubernetes pod rescheduling (a new node, a new IP) is not the same as a
  compose recreate; the Kustomize smoke test is separate and needs a cluster
  this machine does not have.

## RPO / RTO for this drill

- RPO: none — all state is in MySQL, committed before the kill.
- RTO: 2.8 s to a healthy process, readiness 200 within a second of that.
