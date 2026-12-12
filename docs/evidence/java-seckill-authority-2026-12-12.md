# Java seckill authority — 2026-12-12

## Delivered

- Trade exposes a token-protected Netty gRPC `OrderService` on internal port
  `9091` (`COMMERCE_TRADE_GRPC_PORT`).
- `CreateSeckillOrder`, `GetSeckillOrderState` and `ExpireSeckillOrder` are
  implemented over Trade's `seckill_reservation` anchor.
- Policy2 acceptance preserves general/credit `item_type`, face value and bonus
  in `V14__seckill_item_snapshot.sql`.
- Timeout closure compares `created_at + 15 minutes` inside MySQL and returns
  the allocated unit under the same row lock exactly once.
- Compose and K8s expose the gRPC port and admit the Go seckill consumer.

## Cross-language acceptance

The Java service was started through Compose with the real Keycloak-backed
configuration. The generated Go client then called the service at
`127.0.0.1:19092`:

```text
=== RUN   TestGoClientUsesJavaSeckillAuthority
--- PASS: TestGoClientUsesJavaSeckillAuthority (0.10s)
```

The test creates an owned allocation, sends the complete policy2 request,
asserts the returned order number/status, reads the kind-3 state, and verifies
that a fresh reservation cannot expire early.

Supporting Java tests cover:

- unauthenticated and exact-token real gRPC calls;
- Spring runtime listener startup on port 0;
- general and credit snapshot persistence;
- atomic, idempotent timeout release against Testcontainers MySQL;
- migration order including V14.

## Cutover boundary

Compose deliberately still defaults `ORDER_ADDR` to `mall-order:9112`. The Java
endpoint is selected only with:

```text
SECKILL_ORDER_ADDR=trade-service:9091
```

The default stays conservative until the old channel is drained and a rollback
proof is recorded. Seckill payment and fulfilment state are also not yet joined
to the reservation anchor, so this work establishes the gRPC boundary rather
than declaring the full Go-to-Java cutover complete.
