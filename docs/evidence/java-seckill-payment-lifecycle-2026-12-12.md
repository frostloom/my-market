# Java seckill payment and fulfilment lifecycle — 2026-12-12

## Delivered

- V15 adds the buyer tenant, `PENDING_PAYMENT / PAID / CLOSED` state and
  paid/closed timestamps to `seckill_reservation`.
- One payment attempt is allowed per reservation. A repeated begin returns the
  same trade number; a different tenant, amount or provider identity is refused.
- A matched success writes the payment, reservation, allocation and inventory
  ledger in one transaction:
  - allocation `held` decreases and `sold` increases exactly once;
  - ledger `seckill_allocated` decreases and `sold` increases;
  - exactly one HTTP-visible `fulfillment_task` row is created.
- `item_type=1` schedules `PHYSICAL`; `item_type=2` schedules `AI_CREDIT` with
  the accepted face value plus bonus and the trusted policy2 `tenant_id`.
- A timeout closes only an unpaid reservation and returns its allocation unit
  once. A paid reservation cannot be timed out.
- A success callback that arrives after closure keeps the order closed, records
  the payment success and creates one `SECKILL_REFUND_REQUIRED` intent. It never
  schedules fulfilment.
- Go's existing `OrderService` now supports `BeginPayment`, `MarkPaid` and
  `GetOrder` in addition to create/state/expiry. Every method remains protected
  by the single control-plane token.
- RocketMQ policy2 decoding no longer discards `tenant_id`; the contract now
  carries it explicitly.
- `release_requested` is now applied with strict reason validation. A release
  during an active campaign becomes sellable again, a second release is a
  no-op, and a release after campaign close moves the still-held unit to
  ordinary stock. Campaign close is idempotent and returns only the remaining
  unsold quantity.
- With `SECKILL_ORDER_ADDR` explicitly set, the BFF routes only S-voucher
  `GetOrder`, `BeginPayment`, `MarkPaid` and unpaid cancellation to Java Trade.
  Ordinary orders and carts remain on `mall-order`; managed refund fails closed
  instead of falling back to the old writer.
- `GetOrder` and the Go state read project `fulfilled` once the reservation's
  single task is `SHIPPED` or `DELIVERED`; the reservation keeps `PAID` as the
  payment fact rather than overloading it with fulfilment progress.
- A paid order whose one task is still `READY` can request a refund. One
  transaction changes the task to `CANCELLED`, the reservation to `REFUNDING`,
  writes one `seckill_refund` intent and one stable outbox event. Replays return
  the same amount/status. `EXECUTING`, `RESULT_UNKNOWN`, `FAILED`, `SHIPPED` and
  `DELIVERED` tasks are refused rather than guessed safe.
- Refund stock remains `sold` until channel success. This delivery records the
  intent honestly as `refunding`; it does not claim the money or stock moved.
- The refund execution core now leases due `REQUESTED/UNKNOWN` rows. A channel
  success atomically writes `SUCCEEDED`, reservation `REFUNDED`, allocation
  `sold→refunded`, and ledger `sold→ordinary_available`. Unknown outcomes keep
  `REFUNDING`, record `UNKNOWN`, and retry with the same refund reference.
- Refunded allocation units are excluded from campaign-end remainder, so a
  refund and a later campaign close cannot return the same unit twice.
- The worker is dark by default because no live provider adapter exists. Turning
  on `SECKILL_REFUND_EXECUTION_ENABLED=true` without a channel bean fails
  startup rather than fabricating success.
- Java `ListOrders` now returns only the caller tenant's S orders with a stable
  `(created_at, order_id)` cursor. Legacy `mall-order` and Java each attach an
  opaque source cursor to every item, allowing the BFF to merge both authorities
  in descending creation order without duplicating or losing rows when a page
  consumes only part of one source.

## Verification

Passed on 2026-12-12:

```text
./gradlew :services:commerce:trade-service:test --no-daemon
go test ./services/mall-seckill/... -count=1
make proto-check
```

The real generated Go client against Compose Java Trade also passed:

```text
=== RUN   TestGoClientUsesJavaSeckillAuthority
--- PASS: TestGoClientUsesJavaSeckillAuthority (0.13s)
```

That test creates a policy2 reservation, opens payment, reads the pending
order, settles it, reads the paid order, proves the allocation moved to sold,
and proves expiry cannot close the paid order.

## Remaining boundary

- Compose still selects the old order authority unless
  `SECKILL_ORDER_ADDR=trade-service:9091` is set explicitly.
- The provider is still the mock channel; the refund intent is durable but a
  real-channel refund executor is not this delivery.
- Fulfilment tasks are durable and visible to the existing worker. Actual AI
  credit still requires Billing target/token configuration, and physical
  fulfilment still requires a carrier adapter.
- Rows created before V15 have tenant `0`. They are not payable under the new
  tenant check and naturally expire through the authoritative timeout path.
