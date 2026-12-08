# Fault drill: broker restart

**Constraint under test** (Plan 4 Global Constraints): RocketMQ dispatches
tasks, the row is the authority. A broker outage may delay a fulfilment wake-up;
it must not lose the intent, and the relay must converge on the same event id
once the broker returns.

## Setup

- Dev stack `my-market`, HEAD `30fc631d`, trade-service with the outbox relay
  connected to `rmq-proxy:8081`.
- Baseline: `outbox_event` 28 rows, all `SENT` (14 `PAYMENT_DUE`,
  14 `FULFILLMENT_DUE`).
- `docker stop my-market-rmq-broker-1` — the namesrv and proxy stay up, so the
  relay fails on delivery rather than on connect.

## Observed — during the outage

The buyer path still completed: `TestCommerceApi` PASS in 0.71 s. Payment and
after-sale write their outbox row in the same transaction as the business
change, so the order is real before any message is.

```
PAYMENT_DUE      SENT     14
FULFILLMENT_DUE  SENT     14
PAYMENT_DUE      PENDING   1   attempts=2
FULFILLMENT_DUE  PENDING   1   attempts=2
```

The two new rows stayed PENDING with an increasing attempt count — the relay
retries and does not mark a row SENT that no broker acknowledged. Readiness
stayed 200 `{"status":"UP","datasource":"reachable"}`: `OutboxDeliveryHealth`
reports pending intents but stays UP by design, because Trade can still take
orders while the broker is down and a probe that dialled the broker would turn
the broker's outage into a restart loop for the service that must survive it.

## Observed — recovery

`docker start my-market-rmq-broker-1`; the two rows converged to SENT within
~8 s (attempts reached 10 while the broker was still electing). Same event ids
throughout:

```
dbd2ab209cfd…  PAYMENT_DUE      SENT  attempts=10
e74532a5453e…  FULFILLMENT_DUE  SENT  attempts=10
```

After the restart, across the whole table: 30 rows, all SENT, and no duplicate
work downstream:

```
tasks with more than one effect: (none)
fulfillment_effect rows: 10   DELIVERED tasks: 10
duplicate Billing topups by ref_id: (none)
```

## What this does not prove

- The broker was stopped, not killed mid-fsync; a hard crash could lose
  unflushed messages, which at-least-once delivery covers by re-sending the
  same id — but that path was not exercised here.
- The consumer side was not under load during the restart; a rebalance with
  many in-flight units is covered by the consumer-kill drill instead.
- No lag SLO is claimed.

## RPO / RTO for this drill

- RPO: none — every intent was on disk before the broker was stopped, and all
  of them were delivered.
- RTO: ~8 s from `docker start` to all rows SENT, with no service restart.
