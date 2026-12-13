# Managed allocation provisioning: 2026-12-13

This records Java Trade's consumption of Go's `promotion.prepare` command and
the external-to-internal allocation mapping. The worktree was based on
`cd26afde`.

## Behavior

The Java seckill worker now dispatches `promotion.prepare` before the reservation
branches. It validates the frozen payload and calls:

```text
inventory_ledger.allocateToSeckill(
  sku_id       = goods_id,
  quantity     = quantity,
  campaign_ref = "activity:<activity_id>",
  idem_key     = "go-seckill:<activity_id>:<go_allocation_id>"
)
```

The existing unique `inventory_allocation.idem_key` makes prepare replay return
the same Trade allocation. Trade verifies SKU, quantity, campaign reference and
allocation identity, then binds `activity_id`. Reservation and campaign-end
commands resolve Go's external allocation id to that internal row before any
stock movement. A mapping for another activity is deterministic conflict;
an unmapped allocation remains retryable so prepare can arrive first.

No new mapping table or migration was needed: the stable external identity is
stored in the allocation's existing unique idempotency key.

## Verification

Commands were run from the repository root.

| Command | Observed result |
|---|---|
| `./gradlew :services:commerce:trade-service:test --tests 'com.frostloom.market.trade.messaging.rocketmq.RocketMqSeckillWorkerTest'` | PASS |
| `./gradlew :services:commerce:trade-service:test --tests 'com.frostloom.market.trade.seckill.SeckillPersistenceTest.promotionPrepareBindsOneExternalAllocationIdempotently'` | PASS |
| `./gradlew :services:commerce:trade-service:test` | PASS, 2m48s |
| `go test ./deploy/... ./services/mall-bff/... -count=1` | PASS |
| `CGO_ENABLED=0 go build ./...` | PASS |
| `make proto-check` | PASS |

The worker test proves prepare provisions first and a later reservation uses the
internal Trade allocation. The persistence test proves prepare replay returns
one allocation, stores the activity binding, leaves exactly the requested stock
allocated, and refuses a cross-activity resolution.

## Limits

- The mapping assumes `goods_id` is the Trade `sku_id`, matching the existing
  reservation snapshot boundary.
- No live RocketMQ consumer was enabled. The worker and real-MySQL catalog paths
  were exercised independently; a broker-backed prepare→reserve acceptance run
  remains deployment evidence.
