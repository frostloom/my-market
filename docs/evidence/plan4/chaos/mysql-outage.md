# Fault drill: MySQL stopped

**Constraint under test**: MySQL is the commerce authority; with it down the
buyer path cannot work, and the service must say so instead of serving errors
while claiming to be ready.

## Setup

- Dev stack `my-market`, HEAD `f5e2bff1` for the first pass, `f5e2bff1` + the
  readiness fix for the second.
- `docker stop my-market-mysql-1`; its data volume is untouched.

## Pass 1 — before the fix (defect found)

| Probe | During the outage | Expected |
|---|---|---|
| `GET /api/cart` | HTTP 500, `Internal Server Error` | refused, not a fake success |
| `GET /health/liveness` | 200 `UP` | 200 — liveness must not dial infrastructure |
| `GET /health/readiness` | **200 `{"status":"UP"}`** | 503 while the authority is unreachable |
| container health | `healthy` | unhealthy |

Trade logs `CommunicationsException` / `Connection refused` from the scheduled
sweep, which is correct: the worker retries rather than losing the unit.

### Finding

Readiness was fail-open with respect to connectivity. `RequiredConfigHealthIndicator`
checks that a datasource *URL* is configured, not that the database answers, so
the pod kept advertising itself as ready while every request failed. The comment
in that class argues against dialing infrastructure from a **liveness** probe —
which is right — but the same reasoning had been applied to readiness, where it
does not hold: readiness exists precisely to take a pod out of service when its
dependency is gone.

Recorded as a defect, not a passing drill.

## Fix

`ConnectivityHealthIndicator` (health-starter) dials the host service's
`DataSource` from readiness only. It distinguishes three states, which is what
the drill needed:

| State | Readiness |
|---|---|
| key absent | DOWN `missing: [...]` (unchanged, still fatal) |
| configured, connection refused / invalid / timeout | DOWN `datasource: unreachable\|invalid\|timeout` |
| configured, connection validates | UP `datasource: reachable` |

It runs under a 2 s timeout so a blackholed route still answers, caches its
result for 1 s because the endpoint needs no token, and never restacks a second
attempt on a host that is still not answering. Liveness is untouched. The
indicator is picked up only when the service context has a `DataSource` bean,
so a service that builds its own sources elsewhere still starts.

Tests (all watched failing first):
`ConnectivityReadinessTest` (10 cases: refused, invalid, reachable, no
credential in the detail, 503 mapping, liveness unaffected, no-datasource
service, hanging connect answered within the timeout, cache holds one
connection across three scrapes, hanging attempt not restacked) and
`HealthAutoConfigurationTest` (3 cases: the context picks up a reachable source,
a refused one, and still starts without any source).

## Pass 2 — after the fix, same drill

Trade image rebuilt from the fix (`my-market/trade-service:local`, jar verified
to contain `ConnectivityHealthIndicator`), container recreated.

```
before stop : readiness=200 {"status":"UP","datasource":"reachable"}
docker stop my-market-mysql-1
t=1         : readiness=503 {"status":"DOWN","datasource":"timeout"}
              liveness=200 {"status":"UP"}
              /api/cart=401 (no token; the 500 path needs a bearer token)
docker start my-market-mysql-1
t=3s        : readiness=200 {"status":"UP","datasource":"reachable"}
              container health=healthy, restarts=0
```

The container healthcheck in this compose file probes `/health/liveness`, so it
stayed `healthy` throughout — deliberately: a container marked unhealthy on a
database outage would be restarted by anything that acts on health, which is the
liveness failure mode this design avoids. In Kubernetes the readiness probe is
what removes the pod from the Service, and that now answers 503.

After recovery, `TestCommerceApi -count=2` passes both runs (0.35 s / 0.23 s)
with no manual intervention.

## RPO / RTO for this drill

- RPO: none — the outage was a stop, not a loss; committed rows are on disk.
- RTO: readiness returned 200 within 3 s of MySQL starting; no service restart
  was needed.
