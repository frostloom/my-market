# Fault drill: Redis stopped

**Constraint under test** (Plan 4 Global Constraints): Redis is not on the
commerce authority path. Its loss may cost rate limiting; it must not stop a
buyer from paying, and services must keep answering.

## Setup

- Dev stack `my-market`, HEAD `30fc631d`.
- `docker stop my-market-redis-1`.
- Redis is used by the Go services (rate limiting, seckill buckets) and by
  Billing; the Java commerce services do not use it.

## Observed

| Probe | During the outage |
|---|---|
| `GET /api/cart`, checkout, payment, after-sale (`TestCommerceApi`) | **PASS** (0.72 s) |
| Billing `/healthz` | 200 |
| Billing container health | `healthy` |
| `seckill-persist` consumer | logs `failed to dial … lookup redis: no such host` on its republish pass; keeps retrying |
| Redis after `docker start` | healthy in ~6 s |

The buyer path never noticed: trade-service and the edge hold no Redis
dependency, so the only observable effect was the seckill consumer's periodic
passes logging a retryable error.

## Finding — fail-open rate limiting is deliberate and tested

The seckill token bucket is fail-open on a Redis error:
`TestSeckillRateLimitFailOpenOnRedisError` asserts a 202 when Redis is
unreachable (and when the client is nil). That is a real trade-off, not an
oversight: the bucket protects a promotion, and refusing every seckill request
because the limiter is down would be a self-inflicted outage. The cost is that
during a Redis outage the limiter enforces nothing, so the seckill service's own
stock reservation is the only backstop. Recorded here so the trade-off is
visible rather than inferred.

## What this does not prove

- No Redis failover was exercised: this is a single node, stopped and started.
  `ops/runbooks/redis-failover.md` describes the failover path and states that
  it is untested in this deployment.
- The seckill limiter's behaviour under load with Redis down was not measured;
  only that the middleware fails open.
- No RPO claim: Redis holds rate-limit buckets and caches here, no commerce
  authority data.

## RPO / RTO for this drill

- RPO: rate-limit buckets are lost on a restart; they are ephemeral by design.
- RTO: ~6 s from `docker start` to a healthy container; no service restart
  required.
