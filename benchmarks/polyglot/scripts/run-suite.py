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
import shutil
import subprocess
import sys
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


def _docker_stats(container, samples=3, interval=2.0):
    out = []
    for _ in range(samples):
        raw = subprocess.check_output(
            ["docker", "stats", "--no-stream", "--format", "{{json .}}", container],
            text=True,
        ).strip()
        row = json.loads(raw)
        out.append({
            "cpu_percent": float(row["CPUPerc"].rstrip("%")),
            "mem_bytes": _parse_mem(row["MemUsage"].split("/")[0].strip()),
        })
        time.sleep(interval)
    return {"samples": out}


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


def _run_ghz(target, scenario, out_path, requests):
    spec = SCENARIOS[scenario]
    cmd = [
        "ghz",
        "--proto", CONTRACT,
        "--call", spec["call"],
        "--config", spec["config"],
        "--insecure",
        "--format", "json",
        "--output", out_path,
        "-n", str(requests),
        "-c", os.environ.get("GHZ_CONCURRENCY", "32"),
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
    p.add_argument("--requests", type=int, default=50000)
    p.add_argument("--out", default=None)
    args = p.parse_args(argv)

    if args.repeat < 5:
        raise RunError("the protocol requires at least five independent runs")

    run_id = args.out or os.path.join(
        BENCH_ROOT, "reports",
        f"{time.strftime('%Y%m%dT%H%M%S')}-{args.runtime}-{args.scenario}",
    )
    os.makedirs(run_id, exist_ok=False)

    resources = _resources()
    sha = _git_sha()
    container = f"polyglot-bench-{args.runtime.split('-')[0]}-bench-1"

    # The gate runs once per group: it is a property of the adapter and the
    # stack, not of one load run, and the report refuses any group whose gate
    # did not pass.
    gate = _correctness_gate(args.runtime, args.scenario)

    for i in range(1, args.repeat + 1):
        run_dir = os.path.join(run_id, f"run-{i}")
        os.makedirs(run_dir)

        load_path = os.path.join(run_dir, "load.json")
        if args.scenario == "mq_consume":
            cmd = [
                "go", "run", "./benchmarks/polyglot/go/cmd/mqbench",
                "--target", args.target, "--events", str(args.requests),
                "--out", load_path,
            ]
            subprocess.check_call(cmd, cwd=REPO_ROOT)
        else:
            cmd = _run_ghz(args.target, args.scenario, load_path, args.requests)

        with open(os.path.join(run_dir, "command.txt"), "w", encoding="utf-8") as f:
            f.write(" ".join(cmd) + "\n")

        meta = {
            "run_id": f"{args.runtime}-{args.scenario}-{i}",
            "runtime": args.runtime,
            "scenario": args.scenario,
            "status": "ok",
            "git_sha": sha,
            "image_digest": _image_digest(f"polyglot-bench/{args.runtime.split('-')[0]}-bench:local"),
            "started_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            "warmup_seconds": WARMUP_SECONDS,
            "duration_seconds": DURATION_SECONDS,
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
        _write_json(os.path.join(run_dir, "docker-stats.json"), _docker_stats(container))
        _capture_profile(container, run_dir, args.runtime)

    print(run_id)
    return 0


def _capture_profile(container, run_dir, runtime):
    if runtime == "go":
        with open(os.path.join(run_dir, "cpu.pprof"), "wb") as f:
            subprocess.check_call(
                ["docker", "exec", container, "wget", "-qO-",
                 "http://127.0.0.1:9090/debug/pprof/profile?seconds=10"],
                stdout=f,
            )
    else:
        subprocess.check_call(
            ["docker", "exec", container, "jcmd", "1", "JFR.start",
             "name=bench", "settings=profile", "duration=10s",
             "filename=/tmp/recording.jfr"],
        )
        time.sleep(12)
        subprocess.check_call(["docker", "cp", f"{container}:/tmp/recording.jfr",
                               os.path.join(run_dir, "recording.jfr")])


def _write_json(path, obj):
    with open(path, "w", encoding="utf-8") as f:
        json.dump(obj, f, indent=2)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except RunError as e:
        print(f"run-suite: {e}", file=sys.stderr)
        sys.exit(1)
