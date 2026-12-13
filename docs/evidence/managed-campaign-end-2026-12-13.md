# Managed campaign-end bridge: 2026-12-13

This records the durable Go→Java command that closes a stopped campaign's Trade
allocation. The worktree was based on `39f1d697`.

## Behavior

When a managed promotion reaches `stopped`, the same SQL transaction that writes
the stop state and local kind2 return also writes one
`mall_message_outbox` row:

```text
event_type = seckill.campaign.end_requested
event_id = seckill.campaign.end_requested:<activity_id>:<promotion_version>
aggregate_id = <activity_id>
aggregate_version = <promotion_version>
schema_version = 2
payload = {"activity_id":…,"allocation_id":…,"promotion_version":…}
```

If writing that row fails, the stop rolls back. The existing promotion relay
publishes it with at-least-once retry; publish failure leaves the row pending.
Java's seckill worker strictly validates the event identity and calls
`closeCampaign(allocationId, activityId)`. A replay is idempotent. A wrong
activity/allocation pairing is classified as a deterministic poison message,
not retried forever.

## Verification

Commands were run from the repository root. The Go MySQL tests used the private
`my-market-r4-verify` schema and credentials from its ignored env file.

| Command | Observed result |
|---|---|
| `go test ./services/mall-seckill/internal/store -run 'TestTask5b|TestStopPromotion|TestRelay|TestPromotion' -count=1` | PASS |
| `go test ./services/mall-seckill/internal/store -run TestCampaignEndPublishFailureStaysRetryable -count=1` | PASS |
| `./gradlew :services:commerce:trade-service:test --tests 'com.frostloom.market.trade.messaging.rocketmq.RocketMqSeckillWorkerTest' --tests 'com.frostloom.market.trade.seckill.SeckillReservationParityTest'` | PASS |
| `make proto-check` | PASS |
| `go test ./services/mall-seckill/... -count=1` | PASS; `internal/store` 426.405s |
| `./gradlew :services:commerce:trade-service:test` | PASS, 3m21s |
| `go test ./deploy/... ./services/mall-bff/... -count=1` | PASS |
| `CGO_ENABLED=0 go build ./...` | PASS |
| `make build-check` / `make verify-platform-plans` | PASS, 26 documents validated |

The Go tests prove one idempotent intent, transactional rollback if the intent
cannot be written, exact relay identity, and retry after broker failure. The
Java tests prove the remainder is returned, replay is idempotent, and a
cross-activity close is poisoned rather than accepted.

## Limits

- The command uses the allocation id already known to both sides. The separate
  promotion-prepare provisioning path still has to make that mapping real in a
  deployment.
- No live consumer was enabled for this run. The Java worker and SQL close paths
  were exercised in their existing test suites; this evidence does not claim a
  broker-backed production drain.
