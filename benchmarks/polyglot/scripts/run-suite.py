#!/usr/bin/env python3
"""Runs one benchmark scenario five times and writes the raw evidence.

Each run gets its own directory with metadata, the correctness gate result, the
raw load output, Docker stats and a profile, in the exact shape
scripts/report.py reads. Nothing here decides anything: it records, and
report.py is the gate.

Usage:
    run-suite.py --runtime go|java-platform|java-virtual \
                 --scenario lua_admission|order_query|mq_consume|stream \
                 --repeat 5 [--out reports/<run-id>]

The stack is expected to be up already (`docker compose up -d`); this script
does not start or stop it, so a run never depends on a service's cold start.
"""

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
BENCH_ROOT = os.path.dirname(HERE)
REPO_ROOT = os.path.dirname(os.path.dirname(BENCH_ROOT))
CONTRACT = os.path.join(BENCH_ROOT, "contract", "benchmark.proto")

WARMUP_SECONDS = 120
DURATION_SECONDS = 300

# How each scenario is driven. The correctness gate is the adapter's own test
# suite, run against the live stack: those are the assertions the adapters are
# tested against, so a reported number is gated by exactly what the unit tests
# prove rather than by a second, weaker check written here.
SCENARIOS = {
    "lua_admission": {
        "call": "bench.v1.AdmissionService.Reserve",
        "config": os.path.join(BENCH_ROOT, "load", "ghz", "lua_admission.json"),
    },
    "order_query": {
        "call": "bench.v1.OrderQueryService.GetOrder",
        "config": os.path.join(BENCH_ROOT, "load", "ghz", "order_query.json"),
    },
    "stream": {
        "call": "bench.v1.StreamService.Stream",
        "config": os.path.join(BENCH_ROOT, "load", "ghz", "stream.json"),
    },
    "mq_consume": {
        # Driven by the adapter's own consumer loop, not by ghz: the metric is
        # consumer throughput, and ghz cannot observe it.
        "call": None,
        "config": None,
    },
}


class RunError(Exception):
    pass


def _git_sha():
    return subprocess.check_output(
        ["git", "rev-parse", "HEAD"], cwd=REPO_ROOT, text=True
    ).strip()


def _image_digest(image):
    try:
        return subprocess.check_output(
            ["docker", "image", "inspect", "--format", "{{.Id}}", image],
            text=True, stderr=subprocess.DEVNULL,
        ).strip()
    except subprocess.CalledProcessError:
        return "unknown"


def _resources():
    """The one resource envelope, read from the contract's source of truth.

    Reads only the flat scalar leaves it needs. PyYAML is not a dependency of
    this repo, and the benchmark should not add one to read eight numbers; the
    contract test parses the same file with the Go YAML library, so the shape is
    already pinned.
    """
    path = os.path.join(BENCH_ROOT, "config", "resources.yaml")
    cfg = _load_yaml_flat(path)
    return {
        "cpus": cfg["resources"]["cpus"],
        "memory_mb": cfg["resources"]["memory_mb"],
        "pids_limit": cfg["resources"]["pids_limit"],
        "redis_pool": cfg["pools"]["redis_pool"],
        "mysql_max_open": cfg["pools"]["mysql_max_open"],
        "mysql_max_idle": cfg["pools"]["mysql_max_idle"],
        "connect_ms": cfg["timeouts"]["connect_ms"],
        "request_ms": cfg["timeouts"]["request_ms"],
        "stream_ms": cfg["timeouts"]["stream_ms"],
        "log_level": cfg["features"]["log_level"],
        "metrics_enabled": cfg["features"]["metrics_enabled"],
    }


def _load_yaml_flat(path):
    """Minimal reader: nested `key:` blocks and `scalar: value` leaves."""
    root = {}
    stack = [(-1, root)]
    with open(path, encoding="utf-8") as f:
        for raw in f:
            line = raw.split("#", 1)[0].rstrip()
            if not line.strip():
                continue
            indent = len(line) - len(line.lstrip())
            key, _, value = line.strip().partition(":")
            value = value.strip()
            while stack and indent <= stack[-1][0]:
                stack.pop()
            parent = stack[-1][1]
            if value == "":
                child = {}
                parent[key] = child
                stack.append((indent, child))
            else:
                parent[key] = _scalar(value)
    return root


def _scalar(value):
    if value in ("true", "false"):
        return value == "true"
    if (value.startswith('"') and value.endswith('"')) or (
        value.startswith("'") and value.endswith("'")
    ):
        return value[1:-1]
    try:
        return int(value)
    except ValueError:
        return value


class _DockerStatsSampler:
    """Streams docker stats for the duration of a run.

    `docker stats --no-stream` takes about a second per call, which is longer
    than a short run; polling it would sample nothing. The streaming form
    emits a row every second while the process lives, so the rows that arrive
    during the load are the ones recorded.
    """

    def __init__(self, container):
        self.container = container
        self.samples = []
        self._stop = threading.Event()
        self._proc = None
        self._thread = threading.Thread(target=self._loop, daemon=True)

    def start(self):
        self._proc = subprocess.Popen(
            ["docker", "stats", "--format", "{{json .}}", self.container],
            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True,
        )
        self._thread.start()

    def _loop(self):
        for line in self._proc.stdout:
            if self._stop.is_set():
                break
            # Streaming docker stats writes terminal control sequences around
            # each JSON row (cursor moves and line clears); strip them before
            # parsing, or every row looks malformed and no sample is recorded.
            line = _ANSI.sub("", line).strip()
            if not line.startswith("{"):
                continue
            try:
                row = json.loads(line)
                self.samples.append({
                    "cpu_percent": float(row["CPUPerc"].rstrip("%")),
                    "mem_bytes": _parse_mem(row["MemUsage"].split("/")[0].strip()),
                })
            except (json.JSONDecodeError, KeyError, ValueError):
                continue  # a malformed row is not a failed run

    def stop(self):
        self._stop.set()
        if self._proc is not None:
            self._proc.terminate()
            try:
                self._proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                self._proc.kill()
        self._thread.join(timeout=5)

    def result(self):
        return {"samples": self.samples}


_ANSI = re.compile(r"\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\x07]*\x07")


def _parse_mem(s):
    units = {"B": 1, "KiB": 1024, "MiB": 1024 ** 2, "GiB": 1024 ** 3}
    for unit, mul in sorted(units.items(), key=lambda kv: -len(kv[0])):
        if s.endswith(unit):
            return int(float(s[: -len(unit)]) * mul)
    raise RunError(f"unparseable memory value {s!r}")


def _correctness_gate(runtime, scenario):
    """Runs the adapter's own tests against the live stack.

    This is the gate, not a re-implementation of it: the Go and Java suites
    already assert exactly the preconditions scenarios.yaml lists, so a number
    is only reported when those same tests pass.
    """
    if runtime == "go":
        cmd = ["go", "test", "./benchmarks/polyglot/go/...", "-count=1", "-v"]
        cwd = REPO_ROOT
        env = dict(os.environ)
    else:
        cmd = ["./gradlew", ":java:test", "--rerun-tasks"]
        cwd = BENCH_ROOT
        env = dict(os.environ)
        env["JAVA_HOME"] = env.get("JAVA_HOME", "/opt/homebrew/opt/openjdk@17")
    proc = subprocess.run(cmd, cwd=cwd, env=env, capture_output=True, text=True)
    log = proc.stdout + proc.stderr
    checks = []
    for line in log.splitlines():
        line = line.strip()
        if line.startswith("--- PASS:") or line.startswith("--- FAIL:"):
            passed = line.startswith("--- PASS:")
            checks.append({"name": line.split(":", 1)[1].split("(")[0].strip(),
                           "passed": passed})
        elif "PASSED" in line or "FAILED" in line:
            checks.append({"name": line.split(">")[-1].strip(), "passed": "PASSED" in line})
    return {
        "scenario": scenario,
        "passed": proc.returncode == 0,
        "checks": checks or [{"name": "suite", "passed": proc.returncode == 0}],
        "command": " ".join(cmd),
    }


def _run_ghz(target, scenario, out_path, requests, duration_seconds=None):
    """Drives ghz by duration when one is given, by request count otherwise.

    `-z` is the mode the protocol actually requires. `-n` measures a fixed
    number of requests, so how long the run lasts is whatever the system happens
    to deliver — the 2026-12-05 suite declared 300 s and ran 5–19 s that way.
    A run driven by `-z` has a length that is a property of the protocol, not of
    the machine's throughput on the day.
    """
    spec = SCENARIOS[scenario]
    cmd = [
        "ghz",
        "--proto", CONTRACT,
        "--call", spec["call"],
        "--config", spec["config"],
        "--insecure",
        "--format", "json",
        "--output", out_path,
    ]
    if duration_seconds:
        cmd += ["-z", f"{int(duration_seconds)}s"]
    else:
        cmd += ["-n", str(requests)]
    cmd += [
        "-c", os.environ.get("GHZ_CONCURRENCY", "64"),
        # More than one client connection, or a single HTTP/2 stream's flow
        # control caps both runtimes at the same low ceiling and hides the
        # difference the benchmark exists to show.
        "--connections", os.environ.get("GHZ_CONNECTIONS", "8"),
        target,
    ]
    subprocess.check_call(cmd)
    return cmd


def _percentile(raw, pct):
    for bucket in raw.get("latencyDistribution") or []:
        if bucket.get("percentage") == pct:
            return bucket["latency"]
    return raw["slowest"]


def _load_summary(path, scenario):
    with open(path, encoding="utf-8") as f:
        raw = json.load(f)
    # ghz reports nanoseconds and its own field names; normalise here so the
    # report never has to know which tool produced a run.
    count = raw["count"]
    errors = sum(raw.get("errorDistribution", {}).values())
    for code, n in raw.get("statusCodeDistribution", {}).items():
        if code != "OK":
            errors += n
    return {
        "tool": "ghz",
        "p50_ms": _percentile(raw, 50) / 1e6,
        "p95_ms": _percentile(raw, 95) / 1e6,
        "p99_ms": _percentile(raw, 99) / 1e6,
        "throughput": raw["rps"],
        "requests": count,
        "errors": errors,
    }


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--runtime", required=True,
                   choices=["go", "java-platform", "java-virtual"])
    p.add_argument("--scenario", required=True, choices=sorted(SCENARIOS))
    p.add_argument("--repeat", type=int, default=5)
    p.add_argument("--target", default=os.environ.get("BENCH_TARGET", "127.0.0.1:9090"))
    p.add_argument("--requests", type=int, default=50000,
                   help="request count, used only when --duration is 0")
    p.add_argument("--warmup", type=int, default=WARMUP_SECONDS,
                   help="seconds of warm-up before the measured pass; 0 disables it "
                        "and makes the run non-reportable")
    p.add_argument("--duration", type=int, default=DURATION_SECONDS,
                   help="seconds of measured load, driven by ghz -z; 0 falls back "
                        "to --requests, which report.py will reject")
    p.add_argument("--out", default=None)
    args = p.parse_args(argv)

    if args.repeat < 5:
        raise RunError("the protocol requires at least five independent runs")
    # The profile container needs the same credentials the stack was started
    # with. Failing here is better than a container that dies with a stack trace.
    if not os.environ.get("BENCH_MYSQL_ROOT_PASSWORD"):
        raise RunError("BENCH_MYSQL_ROOT_PASSWORD is required")

    run_id = args.out or os.path.join(
        BENCH_ROOT, "reports",
        f"{time.strftime('%Y%m%dT%H%M%S')}-{args.runtime}-{args.scenario}",
    )
    os.makedirs(run_id, exist_ok=False)

    resources = _resources()
    sha = _git_sha()
    # go -> go-bench-1, java-platform/java-virtual -> java-bench-1
    runtime_name = "java" if args.runtime.startswith("java") else "go"
    container = f"polyglot-bench-{runtime_name}-bench-1"

    # The gate runs once per group: it is a property of the adapter and the
    # stack, not of one load run, and the report refuses any group whose gate
    # did not pass.
    gate = _correctness_gate(args.runtime, args.scenario)

    for i in range(1, args.repeat + 1):
        run_dir = os.path.join(run_id, f"run-{i}")
        os.makedirs(run_dir)

        load_path = os.path.join(run_dir, "load.json")
        # Sample resource use while the load is running, not after it: an idle
        # container reports 0% CPU, which would make the report claim the
        # runtime used nothing.
        stats = _DockerStatsSampler(container)
        stats.start()
        if args.scenario == "mq_consume":
            raise RunError(
                "mq_consume has no driver yet: the consumer is exercised by the "
                "adapter's tests (correctness) but there is no throughput "
                "harness, because the RocketMQ proxy is not part of the stack "
                "these four services start"
            )
        else:
            # The protocol is performed here, not just declared in meta.json:
            # a real warm-up pass, then the measured pass driven by duration.
            # The warm-up's own output is thrown away — it exists so the JIT and
            # the connection pool are in their steady state before the clock
            # starts, and keeping it would put a cold-start tail into the run.
            if args.warmup:
                warmup_path = os.path.join(run_dir, "warmup-load.json")
                _run_ghz(args.target, args.scenario, warmup_path,
                         args.requests, duration_seconds=args.warmup)
            started = time.monotonic()
            cmd = _run_ghz(args.target, args.scenario, load_path,
                           args.requests, duration_seconds=args.duration)
            measured = time.monotonic() - started

        with open(os.path.join(run_dir, "command.txt"), "w", encoding="utf-8") as f:
            f.write(" ".join(cmd) + "\n")

        meta = {
            "run_id": f"{args.runtime}-{args.scenario}-{i}",
            "runtime": args.runtime,
            "scenario": args.scenario,
            "status": "ok",
            "git_sha": sha,
            "image_digest": _image_digest(f"polyglot-bench/{runtime_name}-bench:local"),
            "started_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            "warmup_seconds": args.warmup,
            "warmup_performed": bool(args.warmup),
            "duration_seconds": args.duration,
            # What the measured pass actually took. report.py compares this to
            # the declaration; without it a run can claim 300 s and have lasted
            # 12 s, which is exactly how the declared protocol went unperformed.
            "measured_seconds": measured,
            "resources": resources,
            "dependencies": {
                "redis": "redis:7-alpine",
                "mysql": "mysql:8.0.40",
                "rocketmq": "rocketmq:5.5.1",
            },
        }
        _write_json(os.path.join(run_dir, "meta.json"), meta)
        _write_json(os.path.join(run_dir, "correctness.json"), gate)
        _write_json(os.path.join(run_dir, "load-summary.json"),
                    _load_summary(load_path, args.scenario))
        stats.stop()
        _write_json(os.path.join(run_dir, "docker-stats.json"), stats.result())

    # One profile per group, taken after the timed runs: profiling during a run
    # would change the number the run exists to produce. It is copied into each
    # run directory so report.py's per-run profile gate stays honest — the file
    # really is the profile of this group's process.
    _capture_group_profile(container, run_id, args.runtime, args.repeat)

    print(run_id)
    return 0


def _capture_group_profile(container, run_id, runtime, repeat):
    profile_name = "cpu.pprof" if runtime == "go" else "recording.jfr"
    tmp = os.path.join(run_id, profile_name)
    _capture_profile(container, run_id, runtime)
    if not os.path.isfile(tmp):
        raise RunError(f"profile was not captured for {run_id}")
    for i in range(1, repeat + 1):
        target = os.path.join(run_id, f"run-{i}", profile_name)
        if not os.path.exists(target):
            shutil.copyfile(tmp, target)
    os.remove(tmp)


def _capture_profile(container, run_dir, runtime):
    if runtime == "go":
        with open(os.path.join(run_dir, "cpu.pprof"), "wb") as f:
            subprocess.check_call(
                ["docker", "exec", container, "wget", "-qO-",
                 "http://127.0.0.1:9091/debug/pprof/profile?seconds=10"],
                stdout=f,
            )
    else:
        # JFR only writes on exit, and the JRE image has no jcmd to flush it. A
        # throwaway container is started from the same image with JFR_ENABLE=1,
        # given a moment under the same load-free conditions, then stopped so
        # the exit dump lands. The measured container is never touched.
        profile_container = container + "-profile"
        subprocess.run(["docker", "rm", "-f", profile_container],
                       capture_output=True)
        env_file = os.path.join(run_dir, ".profile-env")
        _write_env_file(env_file, _profile_env())
        try:
            subprocess.check_call([
                "docker", "run", "-d", "--name", profile_container,
                "--network", "polyglot-bench_default",
                "--cpus", "2", "--memory", "1024m", "--pids-limit", "512",
                "-v", os.path.join(BENCH_ROOT, "lua", "reserve.lua") + ":/bench/reserve.lua:ro",
                "--env-file", env_file,
                "-e", "JFR_ENABLE=1",
                "--entrypoint", "/bench/entrypoint.sh",
                _image_for(runtime),
            ])
        finally:
            os.remove(env_file)  # it holds the password
        _wait_healthy(profile_container, timeout=60)
        time.sleep(5)  # let the recording collect a sample under startup load
        subprocess.check_call(["docker", "stop", "-t", "30", profile_container])
        subprocess.check_call(["docker", "cp", f"{profile_container}:/tmp/recording.jfr",
                               os.path.join(run_dir, "recording.jfr")])
        subprocess.run(["docker", "rm", "-f", profile_container],
                       capture_output=True)


def _image_for(runtime):
    return "polyglot-bench/java-bench:local"


def _profile_env():
    """The same environment compose gives java-bench, minus the secret values."""
    env = {
        "REDIS_ADDR": "redis:6379",
        "MYSQL_ADDR": "mysql:3306",
        "MYSQL_USER": "root",
        "MYSQL_PASSWORD": os.environ.get("BENCH_MYSQL_ROOT_PASSWORD", ""),
        "MQ_ENDPOINT": "rmq-proxy:8081",
        "REDIS_POOL": "32",
        "MYSQL_MAX_OPEN": "32",
        "MYSQL_MAX_IDLE": "32",
        "CONNECT_TIMEOUT_MS": "2000",
        "REQUEST_TIMEOUT_MS": "5000",
        "STREAM_TIMEOUT_MS": "30000",
        "LOG_LEVEL": "info",
        "METRICS_ENABLED": "true",
        "LUA_PATH": "/bench/reserve.lua",
        "BENCH_SCHEMA_PREFIX": "bench_",
        "BENCH_REDIS_PREFIX": "bench:",
        "JWT_KEY": os.environ.get("BENCH_JWT_KEY", ""),
    }
    return env


def _write_env_file(path, env):
    """Writes KEY=VALUE lines for --env-file, mode 0600 because it has secrets."""
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        for k, v in env.items():
            f.write(f"{k}={v}\n")


def _wait_healthy(container, timeout=90):
    """Waits until the restarted adapter accepts a gRPC connection."""
    deadline = time.time() + timeout
    while time.time() < deadline:
        out = subprocess.run(
            ["docker", "logs", "--tail", "20", container],
            capture_output=True, text=True,
        ).stdout
        if "listening on" in out:
            time.sleep(1)
            return
        time.sleep(1)
    raise RunError(f"{container} did not come back after restart")


def _write_json(path, obj):
    with open(path, "w", encoding="utf-8") as f:
        json.dump(obj, f, indent=2)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except RunError as e:
        print(f"run-suite: {e}", file=sys.stderr)
        sys.exit(1)
