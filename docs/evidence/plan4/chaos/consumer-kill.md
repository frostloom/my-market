# Fault drill: consumer kill

**Constraint under test**: killing a Kafka consumer must not affect the online
path, and the group must rebalance and resume without manual work.

## Setup

- Dev stack `my-market`, HEAD `30fc631d`.
- `docker stop my-market-mall-seckill-consumer-1` (the `seckill-persist` group
  consumer on `seckill.orders`, 3 partitions).
- The buyer path runs against trade-service, which does not share this
  consumer.

## Observed

| Step | Result |
|---|---|
| consumer stopped | container `exited` |
| `TestCommerceApi` | **PASS** (0.39 s) — the online path does not depend on it |
| `docker start` | healthy in ~11 s |
| group state | `Consumer group 'seckill-persist' is rebalancing.` for a few seconds, then one member owning all three partitions |
| committed offsets | `CURRENT-OFFSET = -` (none committed), `LOG-END-OFFSET = 0` — the topic has never carried a record in this stack |

The rebalance completed on its own and the single member took every partition;
no operator action was needed.

## What this does not prove — read this before citing it

The topic is empty, so the rebalance was proven and **lag recovery was not**:
there was no backlog to drain. This drill shows the consumer's failure is
isolated from the buyer path and that the group re-forms; it says nothing about
how fast a real backlog is consumed after a kill.

The restart is also not a kill: `docker stop` sends SIGTERM, so the consumer
left the group cleanly. A SIGKILL would leave the group waiting for the session
timeout before rebalancing — longer, but the same end state.

## RPO / RTO for this drill

- RPO: none — Kafka retains the topic regardless of consumer state; the empty
  topic means nothing could be lost in this run.
- RTO: ~11 s to a healthy consumer, rebalance a few seconds after that.
