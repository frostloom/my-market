# Managed seckill real-broker bridge: 2026-12-13

This is the broker-backed proof for the Go→Java managed seckill command chain.
The worktree was based on `9ffdffec`.

## Observed sequence

The integration test sent three real RocketMQ messages through the private
`my-market-r4-verify` broker:

1. `promotion.prepare` provisioned Trade inventory and bound Go allocation
   `7911` to Trade's internal allocation.
2. `seckill.reservation` for `S20261213120000000001` resolved that binding,
   created one Trade reservation/order, and held one unit.
3. `seckill.campaign.end_requested` resolved the same binding, returned the
   unsold unit to ordinary stock, and closed the allocation.

The consumer used the dedicated verification group
`trade_seckill_order_verify_v1`, never the production group
`trade_seckill_order_v1` and never a frozen R4 group. SQL ran on a disposable
MySQL container. The broker used the private loopback endpoint
`127.0.0.1:28081`.

The private broker's proxy needed its heartbeat topic to exist before startup
because broker auto-creation is disabled. The verification initializer now
creates that topic and both Trade consumer groups.

## Command and result

```bash
SECKILL_REAL_BROKER=1 \
SECKILL_REAL_BROKER_ENDPOINT=127.0.0.1:28081 \
R4_VERIFICATION_OWNER=task9-020a775-r4-seckill \
R4_VERIFICATION_PROJECT=my-market-r4-verify \
./gradlew :services:commerce:trade-service:test \
  --tests 'com.frostloom.market.trade.messaging.rocketmq.RocketMqSeckillRealBridgeTest' \
  --rerun-tasks
```

Observed XML result:

```text
tests="1" skipped="0" failures="0" errors="0" time="1.824"
```

The test asserted:

- the prepare mapping resolved to a Trade allocation owned by the activity;
- the reservation created an order against the mapped internal allocation;
- the campaign close returned exactly one unsold unit;
- the allocation was closed;
- no delivery was recorded as poison.

## Limits

- This proves the command protocol and SQL decision path against a real private
  broker, not a production deployment or a production consumer group.
- The test uses a disposable schema and fixed owned activity/allocation ids.
- It does not enable the production Java consumer or switch ingress defaults.
