# Go/Java polyglot benchmark — conclusion

This is the conclusion the plan's Task 5 Step 6 asks for: which bottleneck each
scenario exposed, what the two runtimes cost in resources, and what it cost to
build.

It draws on **two datasets**, and the difference between them is the main thing
this document has to report:

- **The gated suite** — `benchmarks/polyglot/reports/2026-12-05/report.md`, five
  independent runs per group, correctness gate passed, one resource envelope,
  profiles kept. `report.py` produced it. It was measured while another
  container on the host was consuming ~10 of 14 cores.
- **The re-measurement** — three repetitions per group, run with that container
  paused. It is where the throughput, latency and CPU figures below come from.
  It has **no warm-up, no profiles, and did not go through `report.py`'s gates**.

Only the memory figures come from the gated suite; memory is not sensitive to
CPU contention. Everything else in the results table is from the
re-measurement. "Measurement limitations" at the end says what that costs.

**No result here changes the R4 decision.** The frozen Go seckill path stays as
it is. A faster runtime is one input among several, and the existing assets and
the cost of migrating them weigh more than a throughput ratio.

## What was measured

Two adapters, one contract (`contract/benchmark.proto`), one Lua script
(`lua/reserve.lua`), one Redis, one MySQL, the same `resources.yaml` envelope
(2 CPU, 1024 MB, 512 pids, pool 32/32/32, 2 s connect / 5 s request / 30 s
stream). Load: `ghz`, concurrency 128 over 8 client connections for the two
unary scenarios, 200 000 requests each; concurrency 32 for `stream`, 5 000
stream calls (each carrying 100 frames of 4 KB, so the byte volume is
comparable).

**The protocol was not fully met, and the document should not pretend
otherwise.** The plan requires a ≥2 min warm-up and 300 s of measured load per
run. `run-suite.py` writes `warmup_seconds: 120` and `duration_seconds: 300`
into every `meta.json`, but it never runs a warm-up and it measures a fixed
request count, not a duration: the unary runs lasted 5–19 s and the stream runs
15–25 s. So the recorded protocol fields are **declared, not performed**. The
re-measurement inherits the same shape — three repetitions, each the same fixed
request count, no warm-up.

## Observed results (re-measured with the competing container paused)

> **Corrected 2026-12-05.** The first version of this table was measured while
> the host was busy — the `hindsight` container was consuming ~10 of 14 cores.
> Several runs never received their 2-core quota (Go's admission runs peaked at
> 154% instead of ~200%), so the numbers below them understated Go. Every group
> was re-measured with that container paused, and the table below is the
> corrected set. The superseded numbers, the evidence for why they were wrong,
> and the caveats that apply to the corrected set are in "Measurement
> limitations" at the end.

Throughput, latency and CPU are from three repetitions per group (median, with
min–max range). Memory is from the gated five-run suite, which is the only
figure here that contention does not move.

| Runtime | Scenario | Throughput (median, range) | p99 median | CPU median | Memory |
|---|---|---|---|---|---|
| go | lua_admission | 39 677 /s (39 500–39 755) | 6.2 ms | 148% | 43 MB |
| java-virtual | lua_admission | 25 176 /s (24 990–25 370) | 32.9 ms | 197% | 506 MB |
| go | order_query | 18 693 /s (18 073–19 666) | 18.8 ms | 196% | 43 MB |
| java-virtual | order_query | 18 437 /s (15 376–18 906) | 36.9 ms | 204% | 506 MB |
| go | stream | 489 /s (476–493, ×100 frames) | 135 ms | 18% | 56 MB |
| java-virtual | stream | 479 /s (478–481, ×100 frames) | 211 ms | 28% | 581 MB |

`mq_consume` is not in this table: there is no broker in the stack, so there is
no throughput to report. Its correctness is covered by both adapters' tests.

## Where the time goes

**Where the time goes is, for now, an inference rather than a finding.** Both
adapters produced profiles and the report gate requires one per run, but no
profile was ever read: there is no `pprof -top` output and no JFR analysis in
the record. The explanations below are consistent with the CPU and latency
figures, not demonstrated by them. Reading the two profiles is the cheapest way
to confirm or refute them, and it is listed with the other open items at the
end.

**`lua_admission`: Go is ~1.6× faster, and both are CPU-bound.** Go reaches
39.7k/s at 148% CPU; Java reaches 25.2k/s at 197%. Java is nearer the 2-core
limit and still delivers less, so this is per-request cost inside the adapter
process rather than contention on Redis. Each Java `Reserve` crosses gRPC →
virtual thread → pooled Lettuce connection → Redis and allocates at every hop;
Go's path is shorter. The gap is a real property of the two designs at this
request shape — though how close Java is to the ceiling should be read against
the CPU-accounting caveat in limitation 3.

**`order_query`: the two runtimes are level on throughput; Go wins on tail
latency.** 18 693/s against 18 437/s — a 1% difference, well inside the run-to-run
spread. Go's p99 is half Java's (18.8 ms vs 36.9 ms), and Go gets there at
slightly lower CPU (196% vs 204%). Java's run-to-run range is also much wider
(15.4k–18.9k vs 18.1k–19.7k), which matters for capacity planning: a service
whose peak throughput varies by 23% needs more headroom than one that varies by
8%.

This is the scenario the earlier version of this document got backwards. It
claimed Java was clearly faster; with the competing container paused, it is not.
The corrected result is also the more useful one: it means the difference between
the runtimes is concentrated in admission, not spread across every workload.

**`stream`: level on throughput, Go wins on tail latency and CPU.** 489/s against
479/s — a 2% difference. Go's p99 is 135 ms against Java's 211 ms, and Go uses
18% CPU against Java's 28%. Neither runtime is near its CPU quota here: streaming
is dominated by I/O waiting (pushing 400 KB per call), not compute. The
per-call latency gap is the part worth noting — Java's p99 was also the least
stable number in the whole set (208–308 ms across three runs).

**Memory is the clearest and most consistent difference.** Java holds
506–581 MB against Go's 43–56 MB, in every scenario. That is the JVM baseline —
heap, metaspace, thread stacks, JIT code cache — and it is the cost that would
matter most in a multi-service deployment, more than any throughput ratio here.
It is also the only figure in the table taken from the gated five-run suite
rather than the re-measurement, so it carries the full protocol behind it.

**Where the shared dependencies are not the bottleneck.** In the two unary
scenarios the adapter process is pinned at 148–204% of a 200% quota while its
latency stays flat — the signature of a client-side limit rather than a
dependency that cannot keep up. The streaming scenario is the opposite case:
the adapter uses 18–28% CPU, and there the cost is I/O waiting on 400 KB per
call, not Redis or MySQL either.

This is an inference, not a measurement. The sampler watched the adapter
container only, so there is no recorded CPU figure for Redis or MySQL. What the
data supports is that the adapter was the constrained resource; that Redis was
idle is the reasonable reading, not an observed one.

## What the benchmark cost to build, and what it found

Building it was as informative as running it. Four defects surfaced that the
unit tests alone would not have caught:

1. **A consumer that silently lost events.** The Go consumer claimed an event
   id and then applied the effect; if the effect failed, the claim survived and
   the redelivery skipped it. Both adapters now ask whether the effect
   committed and let the effect write its own record in the same transaction.
2. **A report that accepted failed runs.** Two runs whose every request errored
   (p99 of 0 ms, 4000 errors) were averaged in as if they measured something.
   The gate now rejects any run where every request failed.
3. **A report that accepted a group whose runs disagreed.** One group spanned
   50× in throughput and the median was reported as if it described the system.
   The gate now refuses any group whose max/min exceeds 2×.
4. **Resource asymmetry that looked like a language difference.** The first
   Java numbers were 3–7× worse because the adapter used one shared Redis
   connection and one JDBC connection against Go's pool of 32, and logback
   defaulted to DEBUG. After fixing all three the admission gap narrowed to the
   ~1.6× reported above, and order_query moved from a Java win to a tie.

The lesson is the one the plan's fairness constraint exists for: an unfair
comparison does not announce itself. It produces a plausible number that
happens to be wrong.

## Measurement limitations

Five things about this evidence limit what may be claimed from it, listed in
order of how much they cost. A sixth — that no profile was ever read — is noted
at the start of "Where the time goes".

### 1. The protocol in the plan was not executed

The plan asks for ≥2 min of warm-up and 300 s of measured load per run, five
runs per group. What actually ran was a fixed request count — 200 000 unary
requests (5–19 s), 5 000 stream calls (15–25 s) — with no warm-up, five times.
`run-suite.py` writes `warmup_seconds: 120` and `duration_seconds: 300` into
`meta.json` regardless, so those fields record an intention, not a fact.

What this costs: JVM JIT warm-up is exactly what a short run hides, and Java is
the runtime that benefits from it. The `lua_admission` gap is the one most
likely to be affected — a 5–10 s run may still be in interpreted or C1-compiled
code. The corrected gap of 1.58× is therefore an **upper bound on Go's
advantage**, not a point estimate.

The report's gates cannot catch this, because they check the declared field
rather than the elapsed time. Fixing it means either driving ghz by duration
(`-z`) or asserting `requests / throughput` against the declared duration.

### 2. The re-measurement bypassed every gate

The numbers in the results table come from a harness run outside
`run-suite.py`. It has three repetitions per group, not five; no correctness
gate; no profiles; and it did not produce a `meta.json` that `report.py` would
accept. Its raw output was not saved as a dataset — it exists in this session's
transcript and in the figures above, not as files in the repository.

That is a weaker standard than the plan set, and it is why the gated suite is
still the evidence of record: the re-measurement corrects the gated suite's
**contaminated** throughput, but it does not replace the gated suite's
**protocol**.

### 3. `docker stats` over-reports CPU here

Both containers are pinned to `NanoCpus=2000000000` (verified with
`docker inspect`), so no container can exceed 200%. Java's `order_query`
readings were 204–215% median, with samples up to 266%. The measurement is
therefore biased high by at least 7–33%, most likely because the sampler
counts the container's full process tree on a host whose cgroup accounting
does not match Docker Desktop's.

So CPU percentages are comparable between the two runtimes and across runs, but
their absolute values are not trustworthy. "Go reaches 39.7k/s at 148% while
Java reaches 25.2k/s at 197%" survives as a comparison; "Java was 3 points from
its ceiling" does not.

### 4. One raw load file does not match its own summary

`reports/2026-12-05/java-virtual-stream/run-1/load.json` records **200 000**
requests at concurrency 128 over 411 s, while the `load-summary.json` beside it
— and the `command.txt` beside that — record 5 000 requests at concurrency 32.
The summary is what the report read, so the group's median was computed from a
number whose raw file was overwritten. Every other raw file matches its summary.

The likely cause is a reused `--output` path: an earlier 200 000-request run at
concurrency 128 wrote the same file, and the 5 000-request run's output never
landed. The summary was computed in-process from ghz's stdout, so it survived.
Either way the raw evidence for that one run is not the run it claims to be.

The group is the one least affected — Java stream's throughput range is
478–481 /s across the three re-measurements, so nothing in the conclusion turns
on this run. But the file is wrong and should not be cited as-is.

**A related gap in the gate itself:** `report.py` never compares a run's raw
load file to the summary derived from it, so a corrupted raw file passes
unnoticed. It should assert that the raw file's request count matches the
summary's — a one-line check that would have caught this run.

### 5. What was superseded, and why

Measured with the `hindsight` container running (996% CPU, ~10 of 14 cores):

| Runtime | Scenario | Throughput then | Throughput now |
|---|---|---|---|
| go | lua_admission | 36 396 /s | 39 677 /s |
| go | order_query | 13 269 /s | 18 693 /s |
| java-virtual | order_query | 18 085 /s | 18 437 /s |
| go | stream | 234 /s | 489 /s |
| java-virtual | stream | 309 /s | 479 /s |

The tell was CPU: Go's `lua_admission` runs peaked at 154% instead of ~200%,
meaning the container was not getting its quota. Go is a preemptible,
many-threaded runtime, so it lost scheduling slots to the competing container
far more than Java did — Java's readings stayed near 200% throughout. That is
why the contamination pushed Go's numbers down and left Java's roughly intact,
and why the old comparison showed Java winning `order_query`.

**The old claim that Java is clearly faster at `order_query` is retracted.** It
was an artifact of Go not being scheduled. The corrected result is a tie on
throughput with Go ahead on tail latency.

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
it, and the seckill path is the one scenario where Go is clearly ahead: 1.58×
the throughput at a fraction of the memory.

The per-workload picture, stated no more strongly than the evidence allows:

- **Admission / seckill — Go.** A 1.58× throughput gap at 148% CPU against
  Java's 197%, and 43 MB against 506 MB. It is the largest and most consistent
  gap in the set, and the one the shape of the two request paths predicts.
- **Read-heavy query — a tie.** 18 693/s against 18 437/s is a 1% difference
  inside the run-to-run spread. Go's p99 is half Java's (18.8 ms vs 36.9 ms),
  which is the part that matters for a user-facing read path, but the
  throughput case for either language is absent.
- **Streaming — a tie on throughput, Go ahead on tail latency and CPU.** 489/s
  against 479/s, p99 135 ms against 211 ms, 18% CPU against 28%. Neither is
  near its quota; this scenario is I/O-bound for both.
- **Memory — Go, decisively.** ~12× less in every scenario. For a deployment of
  many small services this is the largest and most reliable difference in the
  whole document, and it is the one figure not measured under contention.

If a future service needs Java, budget the ~500 MB baseline explicitly rather
than discovering it in production, and expect the throughput argument to be
about admission, not about reads or streaming.

**What would strengthen this.** Five open items, in order of value:

1. **Read the profiles.** No profile analysis exists, so the causal story in
   "Where the time goes" is inference. A `pprof -top` and a `jfr print` on the
   captured files would confirm or refute it for a few minutes' work.
2. **Run the load by duration with a real warm-up** (`-z` instead of `-n`), so
   Java's JIT is warm and the declared `warmup_seconds`/`duration_seconds`
   become true. This is the item most likely to move the admission ratio.
3. **Bring the re-measurement inside `run-suite.py`** so the corrected numbers
   get five gated runs, correctness checks and profiles of their own.
4. **Add the raw-vs-summary check to `report.py`** and re-capture the corrupted
   `java-virtual-stream/run-1` raw file.
5. **Check the CPU accounting** against a container known to saturate its quota,
   so the >200% readings can be explained rather than merely caveated.

None of them is likely to overturn the admission result, which is large and
consistent across every repetition; any of them could move the two ties.
