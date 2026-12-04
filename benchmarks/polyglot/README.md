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
  scripts/run-suite.py       driver              (Task 5)
  scripts/report.py          report + gate       (Task 5)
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

Then `python3 benchmarks/polyglot/scripts/run-suite.py` (Task 5) runs each
scenario, and `report.py` refuses to report a run whose correctness
preconditions did not hold.

## Prerequisites not yet installed here

Task 5 needs `k6` and `ghz`. Tasks 2–4 do not.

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

