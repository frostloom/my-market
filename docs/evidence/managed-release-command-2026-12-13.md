# Managed release command: 2026-12-13

This records the Go producer for Java Trade's
`seckill.reservation.release_requested` command. It sits on top of
`ca98171f`, which added the read-only managed drain gate.

## Behavior

Managed conflict compensation now follows this order:

1. Decode the durable compensation intent and its frozen policy2 event.
2. For an `S` voucher, publish `ACTIVE_CAMPAIGN` with a 5-second budget.
3. Apply the local Redis compare-delete/return only after the command is sent.
4. Keep the outbox row pending with backoff if the publisher is absent, fails,
   or has an uncertain outcome.
5. Mark the compensation done after both sides accept; replay uses the same
   envelope idempotency key and local restocked marker.

The command identity is stable:

```text
event_id = seckill.reservation.release_requested:<voucher>
event_type = seckill.reservation.release_requested
aggregate_id = <voucher>
schema_version = 2
aggregate_version = 1
payload = {"reservation_id":"<voucher>","reason":"ACTIVE_CAMPAIGN"}
```

Invalid voucher/reason/time and a missing producer are definite pre-send
refusals. A transport error after the publisher is invoked is treated as an
uncertain outcome, so local inventory is not returned on a one-sided success.

## Verification

Commands were run from the repository root. The private MySQL fixture was
`my-market-r4-verify`; credentials came from its ignored env file and are not
recorded.

| Command | Observed result |
|---|---|
| `go test ./services/mall-seckill/internal/seckill -run TestReleaseRequested -count=1` | PASS |
| `go test ./services/mall-seckill/internal/consumer -run TestManagedCompensation -count=1` | PASS |
| `go test ./services/mall-seckill/internal/seckill -count=1` | PASS, 12.246s |
| `go test ./services/mall-seckill/internal/consumer -count=1` | PASS, 68.320s |
| `go test ./services/mall-seckill/cmd/consumer -count=1` | PASS, 1.977s |
| `./gradlew :services:commerce:trade-service:test --tests 'com.frostloom.market.trade.messaging.rocketmq.RocketMqSeckillWorkerTest'` | PASS |

The tests prove stable envelope identity, rejection before transport, uncertain
send masking, release-before-local-return ordering, publish-failure persistence,
and fail-closed behavior when no release publisher is installed.

## Limits

- Buyer cancellation does not use this Go producer: the BFF already routes a
  managed `S` cancellation to Java Trade's `CancelOrder` RPC, which performs the
  release.
- This does not yet close a whole campaign/allocation. The handover still needs
  a durable campaign-end bridge for the unsold remainder.
- No live Java consumer was enabled for this run; the Java codec/worker already
  has release-command tests, while these tests pin the Go producer and consumer
  ordering.
