# Polyglot benchmark: Go vs Java on the same contract

A deliberately small, self-contained comparison of two runtimes executing the
**same** four scenarios against the **same** Redis, MySQL and RocketMQ, under
the **same** limits. It is not a second product system: nothing here imports the
commerce code, touches a product schema, joins a product consumer group or
writes real user data.

The point is resource and boundary behaviour, not a winner. The frozen R4 Go
seckill stays as it is; a benchmark result never triggers a rewrite on its own.

## Layout

```
benchmarks/polyglot/
  contract/benchmark.proto   three gRPC services + the shared message envelope
  contract/scenarios.yaml    the four scenarios, their preconditions and metric
  contract/gen.sh            regenerates gen/ without touching services/mall-gen
  lua/reserve.lua            the one reservation script both adapters load
  config/resources.yaml      the single source of truth for limits and names
  compose.yml                isolated stack: own project, volumes, topics, groups
  scripts/assert-owned.sh    refuses to touch anything this benchmark did not create
  gen/                       generated Go contract code (benchv1)
  tests/contract_test.go     proves the two runtimes are actually fair and isolated
  go/                        Go adapter          (Task 3)
  java/                      Java adapter        (Task 4)
  scripts/run-suite.py       driver: five runs per group + one profile
  scripts/report.py          report + gate: refuses evidence that cannot support a claim
  scripts/seed.py            creates bench_orders and its seed row
  load/ghz/*.json            the load shapes for the three gRPC scenarios
```

## Fairness is enforced, not promised

`tests/contract_test.go` reads `config/resources.yaml` and `compose.yml` and
fails the build unless both runtimes have:

- the same `cpus`, `mem_limit` and `pids_limit`;
- the same Redis/MySQL/MQ addresses, pool sizes and connect/request/stream timeouts;
- the same log level and metrics switch;
- a JWT key taken from one environment variable (a literal secret fails);
- the same single `lua/reserve.lua`, mounted read-only, with its sha256 matching
  the digest declared in `resources.yaml`, and no second copy anywhere in the tree.

It also fails if the project, schema prefix, Redis prefix, topics or groups
overlap any product name — exact or by prefix, in either direction.

Those checks are mutation-tested: changing one runtime's memory limit, renaming
a topic to a product topic, copying the Lua file, or inlining the JWT secret
each makes the contract test fail.

## Isolation

`compose.yml` declares `name: polyglot-bench`, its own volumes and its own
`bench_*` topics and groups. Every service carries `bench.owner=polyglot-bench`.
`scripts/assert-owned.sh` is sourced before any destructive step and refuses a
product project, a container without the label, a schema without the `bench_`
prefix, or a Redis key without the `bench:` prefix.

## Running

Both runtimes need the same injected secrets; they are never committed:

```bash
export BENCH_JWT_KEY="$(openssl rand -hex 32)"
export BENCH_MYSQL_ROOT_PASSWORD="$(openssl rand -hex 32)"
export BENCH_TAG="$(git rev-parse --short HEAD)"
docker compose -f benchmarks/polyglot/compose.yml up -d
```

Then:

```bash
python3 benchmarks/polyglot/scripts/seed.py
python3 benchmarks/polyglot/scripts/run-suite.py \
    --runtime go --scenario order_query --repeat 5
python3 benchmarks/polyglot/scripts/report.py benchmarks/polyglot/reports/<run-id>
```

`run-suite.py` runs the adapter's own test suite as the correctness gate, then
five independent runs. Each run performs the protocol before declaring it: a
warm-up pass whose output is discarded, then a measured pass driven by
`ghz -z` for `--duration` seconds. `report.py` refuses to summarise a set that
has fewer than five runs, mixed resource envelopes, a failed gate, a missing
profile, a short warm-up, a declared warm-up that was not performed, a run
shorter than its declared duration, a raw `load.json` that disagrees with its
`load-summary.json`, a dropped run, or a run whose requests all failed.

Passing `--duration 0` falls back to `--requests`; that shape is still useful
for smoke-testing the harness, and `report.py` rejects it rather than reporting
a number from it.

Profiles are taken once per group, after the timed runs: JFR and pprof both
cost throughput, and a run that is being timed must not also be profiled. The
profile is copied into each run directory so the per-run gate stays honest.

### What is not measured

`mq_consume` has no throughput harness. The consumer's correctness is covered
by both adapters' tests (one effect per event, redelivery, ACK failure,
transient effect failure, concurrent redelivery), but the stack started above
does not include the RocketMQ proxy, so there is no broker to drive. The
scenario is reported as missing rather than approximated with a fake broker.

## Prerequisites

The load generator is `ghz`. It is not a repository dependency; install it with
`go install github.com/bojand/ghz/cmd/ghz@v0.120.0` and put it on `PATH`.

`k6` is not used: it has no RocketMQ extension, and the only scenario it could
have driven is the one with no harness.

The Java adapter targets Java 21 (virtual threads). Any JDK can run the Gradle
wrapper — `settings.gradle.kts` registers the foojay toolchain resolver, so a 21
toolchain is downloaded on first build if the machine has none. Here that means
`JAVA_HOME=/opt/homebrew/opt/openjdk@17 ./gradlew :java:test`, because the
installed JDK 27 is too new for Gradle 8.10.2 to launch.

The Java integration tests skip unless the benchmark stack is reachable:

```bash
BENCH_REDIS_ADDR=127.0.0.1:16379 \
BENCH_MYSQL_JDBC_URL="jdbc:mysql://127.0.0.1:13306/?user=root&password=..." \
  ./gradlew :java:test
```

`BENCH_MYSQL_JDBC_URL` is separate from the Go side's `BENCH_MYSQL_DSN` because
a JDBC URL is a different grammar; one string cannot honestly serve both.

