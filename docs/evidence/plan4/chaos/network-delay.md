# Fault drill: network delay on the trade service

**Constraint under test** (Plan 4 Global Constraints): a slower link may slow
commerce down; it must not turn a page into a timeout, and readiness must still
answer within its probe budget.

## Setup

- Dev stack `my-market`, HEAD `30fc631d` (readiness fix in), trade-service image
  built from that commit.
- Delay injected into the running container's own network namespace, so it hits
  every egress — MySQL and the broker alike:
  `docker run --rm --privileged --network container:my-market-trade-service-1 alpine sh -c 'apk add iproute2; tc qdisc add dev eth0 root netem delay 200ms'`
- Removed afterwards with `tc qdisc del dev eth0 root`; the namespace shows
  `qdisc noqueue` again.

## Pass 1 — before the pooling fix (defect found)

| Measurement | Baseline | At 200 ms RTT |
|---|---|---|
| `GET /api/cart` | 15 ms | **6.0 s** |
| `POST /api/checkout` | 31 ms | **32.8 s** |
| `GET /health/readiness` | 7 ms, 200 | 8.0 s, 503 `datasource: timeout` |
| `GET /health/liveness` | 4 ms, 200 | 6.0 s, 200 |
| `TestCommerceApi` | PASS | **FAIL** — client timeout on `/api/cart` |

At 100 ms RTT a cart read was 3.0 s and at 30 ms it was 0.92 s: the response
time was almost exactly 30 round trips. Counting them at the server confirmed
it: **one `GET /api/cart` opened 5 new MySQL connections, one readiness probe
opened 2**. The datasource was a `DriverManagerDataSource`, which opens a
connection per `getConnection()` and closes it again, so every JDBC call paid a
TCP connect, a handshake and an auth round trip. `HikariCP` was already on the
runtime classpath; nothing was using it.

Readiness was honest throughout — it answered 503 with `datasource: timeout`
while the database was slow rather than lying — and liveness stayed 200, which
is the split working. The defect was latency, not truthfulness.

## Fix

`TradeConfiguration` and `MerchantConfiguration` build a `HikariDataSource`
instead of a `DriverManagerDataSource`: pool of 10, one idle connection kept
warm, 2 s connect timeout, `initializationFailTimeout(-1)` so construction
never dials. That last part is what keeps the readiness behaviour: the process
still boots with MySQL down and reports 503 rather than crash-looping.

Tests, each watched failing first:
`TradeDataSourceTest` (5 sequential uses open at most one connection; the pool
constructs and fails promptly with no server; a refused connect answers in under
5 s) and `EdgeDataSourceTest` (the same for the edge).

## Pass 2 — after the fix, same drill

| Measurement | Baseline | At 30 ms RTT | At 200 ms RTT |
|---|---|---|---|
| `GET /api/cart` | 8 ms | 0.21–0.33 s | 1.2–2.2 s |
| `POST /api/checkout` | 33 ms | — | **11.5 s** (was 32.8 s) |
| `GET /health/readiness` | 7 ms, 200 | 0.38 s, 200 | 0.61 s, 200 |
| `TestCommerceApi -count=2` | PASS | — | **PASS / PASS** (25.8 s, 26.6 s) |

Three cart reads now open **1** connection between them. The buyer path
completes at 200 ms where it previously timed out.

Checkout is still ~58 round trips' worth of latency: `JdbcCheckoutRepository`
issues 19 statements, and several are read-modify-write pairs. That is a
separate, smaller problem than paying a connect per statement, and it is
recorded here rather than fixed in this pass.

## What this does not prove

- The delay was applied to the trade service's egress only; the edge and the
  Go services were not delayed in the same run.
- No SLO is claimed for the delayed period; the numbers above are single-run
  measurements on a laptop, not a load test.
- Cross-AZ latency in a real cluster is both smaller and more variable; the
  drill's value is the ratio between baseline and delayed, not the absolute
  seconds.

## Recovery

`tc qdisc del dev eth0 root`; readiness returned to 200 immediately and the
next `TestCommerceApi` run passed in 0.35 s. No restart was needed, and the
container's own healthcheck never went red (it probes liveness, by design).
