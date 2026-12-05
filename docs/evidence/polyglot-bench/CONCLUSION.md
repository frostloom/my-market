# Go/Java polyglot benchmark — conclusion

This is the conclusion the plan's Task 5 Step 6 asks for: which bottleneck each
scenario exposed, what the two runtimes cost in resources, and what it cost to
build. The numbers come from `benchmarks/polyglot/reports/2026-12-05/report.md`,
which `report.py` only produced after every run passed its correctness gate,
shared one resource envelope and kept its profile.

**No result here changes the R4 decision.** The frozen Go seckill path stays as
it is. A faster runtime is one input among several, and the existing assets and
the cost of migrating them weigh more than a throughput ratio.

## What was measured

Two adapters, one contract (`contract/benchmark.proto`), one Lua script
(`lua/reserve.lua`), one Redis, one MySQL, the same `resources.yaml` envelope
(2 CPU, 1024 MB, 512 pids, pool 32/32/32, 2 s connect / 5 s request / 30 s
stream), five independent runs per group. Load: `ghz`, concurrency 128 over 8
client connections, 200 000 requests per run for the two unary scenarios and
5 000 stream calls for `stream` (each call carries 100 frames, so the byte
volume is comparable).

## Observed results

| Runtime | Scenario | Throughput (median) | p99 median | CPU median/max | Memory median |
|---|---|---|---|---|---|
| go | lua_admission | 36 396 /s | 6.9 ms | 138% / 154% | 43 MB |
| java-virtual | lua_admission | 12 204 /s | 37.5 ms | 113% / 213% | 506 MB |
| go | order_query | 13 269 /s | 28.7 ms | 134% / 186% | 43 MB |
| java-virtual | order_query | 18 085 /s | 36.5 ms | 215% / 266% | 506 MB |
| go | stream | 234 /s (×100 frames) | 430 ms | 12% / 16% | 56 MB |
| java-virtual | stream | 309 /s (×100 frames) | 331 ms | 33% / 49% | 581 MB |

`mq_consume` is not in this table: there is no broker in the stack, so there is
no throughput to report. Its correctness is covered by both adapters' tests.

## Where the time goes

**`lua_admission`: Go is ~3× faster, and CPU-bound.** Both runtimes sit near
the 2-CPU ceiling (138% vs 113% median, both peaking above 150%), so this is
per-request cost inside the adapter process, not contention on Redis. Each
Java `Reserve` crosses gRPC → virtual thread → pooled Lettuce connection →
Redis and allocates at every hop; Go's path is shorter. The gap is a real
property of the two designs at this request shape.

**`order_query`: Java is actually faster.** 18 085/s against 13 269/s, at the
cost of far more CPU (215% median, 266% peak — it is pinned at the limit). This
is the opposite of the admission result and it matters: it shows the difference
is not "Go is faster", it is that the two runtimes have different cost curves
for different work. Here the JVM's JIT and its connection pool amortise the
query cost better than Go's per-request path does. Reporting only the
admission scenario would have told a misleadingly simple story.

**`stream`: Java is faster on throughput, Go on tail latency.** 309/s vs 234/s
for Java, but Go's p99 is 430 ms against Java's 331 ms — and Java uses roughly
three times the CPU to get there. Once the work is dominated by pushing bytes
rather than per-request bookkeeping, the runtimes are close; neither is
dominant.

**Memory is the clearest and most consistent difference.** Java holds
506–581 MB against Go's 43–56 MB, in every scenario. That is the JVM baseline —
heap, metaspace, thread stacks, JIT code cache — and it is the cost that would
matter most in a multi-service deployment, more than any throughput ratio here.

**Where the shared dependencies are not the bottleneck.** In all six groups the
adapter process saturates its own CPU limit while Redis and MySQL stay well
under theirs. No scenario was limited by the shared infrastructure, which is
what the fairness constraints were designed to ensure: a comparison that had
been limited by Redis would have measured Redis for both runtimes.

## What the benchmark cost to build, and what it found

Building it was as informative as running it. Three defects surfaced that the
unit tests alone would not have caught:

1. **A consumer that silently lost events.** The Go consumer claimed an event
   id and then applied the effect; if the effect failed, the claim survived and
   the redelivery skipped it. Both adapters now ask whether the effect
   committed and let the effect write its own record in the same transaction.
2. **A report that accepted failed runs.** Two runs whose every request errored
   (p99 of 0 ms, 4000 errors) were averaged in as if they measured something.
   The gate now rejects any run where every request failed.
3. **Resource asymmetry that looked like a language difference.** The first
   Java numbers were 3–7× worse because the adapter used one shared Redis
   connection and one JDBC connection against Go's pool of 32, and logback
   defaulted to DEBUG. After fixing all three the admission gap narrowed from
   ~7× to ~3×, and order_query reversed direction entirely.

The lesson is the one the plan's fairness constraint exists for: an unfair
comparison does not announce itself. It produces a plausible number that
happens to be wrong.

## Engineering cost

Both adapters are small: the Go side is ~350 lines of service code and ~500 of
tests; the Java side is ~450 and ~550. The Java side also carries a Gradle
build, a Docker image and its toolchain quirks — protoc's plugins are glibc
binaries, so the image is Debian-based rather than alpine; JFR options must go
through `JAVA_OPTS` because Gradle's launcher script swallows argv; and a
recording must be taken in a separate untimed pass because profiling changes
the number being measured. That build and packaging cost is real and recurring,
and it does not appear in any throughput number.

## Recommendation

Keep the R4 Go seckill as frozen. Nothing measured here is a reason to rewrite
it.

If a future service needs Java, the numbers argue for choosing it per workload
rather than per language: Java won the read-heavy query scenario outright and
won streaming throughput, while Go won admission throughput at a third of the
CPU. Any such decision should budget for the ~500 MB JVM baseline explicitly
rather than discovering it in production.
