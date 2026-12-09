#!/usr/bin/env python3
"""Turns a directory of benchmark runs into a report, or refuses to.

The gate is the point. A benchmark result is only honest when every run of a
group used the same resources, passed its correctness preconditions, ran the
required warm-up and length, kept its profile, and is still present. Any of
those missing means there is no number worth reporting, and this script exits
non-zero rather than printing a plausible-looking one.

Usage:
    python3 report.py <run-dir> [--output report.md]
"""

import argparse
import glob
import json
import os
import statistics
import sys

REQUIRED_RUNS = 5
MIN_WARMUP_SECONDS = 120
# The plan asks for 300 s of measured load per run. Declaring it is not doing
# it, so a run must also have lasted at least this fraction of what it declared.
MIN_DURATION_SECONDS = 300
MIN_DURATION_FRACTION = 0.95
PROFILE_EXTENSIONS = (".pprof", ".jfr", ".prof")

# Five runs of the same system should not differ by more than this. A wider
# spread means the runs measured different states, and a median over them is
# not a number anyone should act on.
MAX_THROUGHPUT_SPREAD = 2.0


class ReportError(Exception):
    """The evidence cannot support a conclusion."""


def _load(path):
    with open(path, encoding="utf-8") as f:
        return json.load(f)


def _read_run(run_dir):
    meta_path = os.path.join(run_dir, "meta.json")
    if not os.path.isfile(meta_path):
        raise ReportError(f"{run_dir}: no meta.json")
    # The summary is what run-suite.py normalises the tool's output into; the
    # raw file (load.json) stays beside it as evidence. Its shape belongs to
    # whichever load generator produced it, so it is not parsed for metrics —
    # but it must exist and must describe the same run (see _assert_raw_matches).
    summary_path = os.path.join(run_dir, "load-summary.json")
    if not os.path.isfile(summary_path):
        raise ReportError(f"{run_dir}: no load-summary.json")
    run = {
        "dir": run_dir,
        "meta": _load(meta_path),
        "correctness": _load(os.path.join(run_dir, "correctness.json")),
        "load": _load(summary_path),
        "stats": _load(os.path.join(run_dir, "docker-stats.json")),
        "raw_path": os.path.join(run_dir, "load.json"),
    }
    run["profiles"] = [
        os.path.basename(p)
        for p in glob.glob(os.path.join(run_dir, "*"))
        if p.endswith(PROFILE_EXTENSIONS)
    ]
    return run


# The load generators name these differently; the summary normalises them.
# Only fields that exist in the raw file are checked, so a generator that omits
# one is not failed for it.
RAW_REQUEST_COUNT_KEYS = ("count", "requests")
RAW_THROUGHPUT_KEYS = ("rps", "throughput")


def _first(raw, keys):
    for key in keys:
        value = raw.get(key)
        if isinstance(value, (int, float)) and not isinstance(value, bool):
            return float(value)
    return None


def _assert_raw_matches(run):
    """The raw load file must describe the run its summary claims to describe.

    run-suite.py computes the summary in-process from the load generator's
    stdout and writes the raw file separately, and nothing compared the two.
    A raw file overwritten by an earlier invocation — a reused `--output` path —
    therefore passed every gate: the 2026-12-05 java-virtual-stream run-1 raw
    file recorded 200 000 requests at concurrency 128 while its summary and
    command.txt recorded 5 000 at concurrency 32.

    The summary is what the report reads, so without this check the group's
    median came from a number its own evidence contradicted. A missing raw file
    is the same failure: evidence that was promised and is not there.
    """
    path = run["raw_path"]
    if not os.path.isfile(path):
        raise ReportError(f"{run['dir']}: no load.json; the raw evidence the summary came from is missing")
    try:
        raw = _load(path)
    except (ValueError, OSError) as exc:
        raise ReportError(f"{run['dir']}: load.json is not readable JSON ({exc})") from exc
    if not isinstance(raw, dict):
        raise ReportError(f"{run['dir']}: load.json is not a JSON object")

    summary = run["load"]
    raw_count = _first(raw, RAW_REQUEST_COUNT_KEYS)
    if raw_count is not None:
        want = summary.get("requests")
        if isinstance(want, (int, float)) and raw_count != want:
            raise ReportError(
                f"{run['dir']}: raw load.json records {raw_count:g} requests but "
                f"load-summary.json records {want:g}; the two files are not the same run"
            )
    raw_tput = _first(raw, RAW_THROUGHPUT_KEYS)
    if raw_tput is not None:
        want = summary.get("throughput")
        # Rounding differs between generators; 1% is far tighter than any real
        # disagreement and far looser than float formatting noise.
        if isinstance(want, (int, float)) and want > 0 and abs(raw_tput - want) / want > 0.01:
            raise ReportError(
                f"{run['dir']}: raw load.json records {raw_tput:.1f}/s but "
                f"load-summary.json records {want:.1f}/s; the two files are not the same run"
            )


def build(root):
    """Reads every run under root and returns the gated summary."""
    # A run directory is one that holds meta.json, wherever it sits. run-suite.py
    # nests them as <root>/<runtime>-<scenario>/run-N, but the report also accepts
    # a flat directory of run-N so a hand-assembled set works the same way.
    run_dirs = sorted(
        os.path.dirname(p) for p in glob.glob(os.path.join(root, "**", "meta.json"), recursive=True)
    )
    if not run_dirs:
        raise ReportError(f"{root}: no runs")

    runs = [_read_run(d) for d in run_dirs]

    # A run that errored, or that someone dropped, is still evidence. Refusing
    # here is what stops "keep the four good ones" from becoming the method.
    for run in runs:
        status = run["meta"].get("status", "")
        if status != "ok":
            raise ReportError(
                f"{run['dir']}: status is {status!r}"
                + (f" ({run['meta'].get('drop_reason')})" if run["meta"].get("drop_reason") else "")
            )

    # Fairness: every run in the whole tree must share one resource envelope.
    # Comparing a Go run with 1024 MB against a Java run with 512 MB is not a
    # comparison, and the report has no way to repair it.
    envelopes = {}
    for run in runs:
        key = json.dumps(run["meta"].get("resources"), sort_keys=True)
        envelopes.setdefault(key, []).append(run["dir"])
    if len(envelopes) > 1:
        detail = "; ".join(f"{len(v)} run(s) e.g. {v[0]}" for v in envelopes.values())
        raise ReportError(f"resource envelopes differ across runs: {detail}")

    # Correctness before any performance number.
    for run in runs:
        corr = run["correctness"]
        if not corr.get("passed"):
            failed = [c["name"] for c in corr.get("checks", []) if not c.get("passed")]
            raise ReportError(
                f"{run['dir']}: correctness gate failed ({', '.join(failed) or 'no detail'})"
            )
        # The adapter's own tests prove the code is right; this proves the load
        # actually reached it. A run whose requests all errored has a latency
        # distribution of zeros and a throughput of nothing — it must not be
        # averaged in as if it measured anything.
        load = run["load"]
        if load.get("errors", 0) >= load.get("requests", 0):
            raise ReportError(
                f"{run['dir']}: every request failed "
                f"({load.get('errors')}/{load.get('requests')}), no measurement"
            )
        if load.get("requests", 0) == 0:
            raise ReportError(f"{run['dir']}: zero requests recorded")

    # The summary is trusted above; this proves it still describes the run whose
    # raw output sits next to it. Checked after the correctness gates so a
    # failed gate is reported as such rather than as an evidence mismatch.
    for run in runs:
        _assert_raw_matches(run)

    # Every run needs a profile, or the number it produced cannot be explained.
    for run in runs:
        if not run["profiles"]:
            raise ReportError(f"{run['dir']}: no profile ({', '.join(PROFILE_EXTENSIONS)})")

    # Warm-up and duration are part of the protocol, not a suggestion — and a
    # declared value is not a performed one. run-suite.py used to write
    # `warmup_seconds: 120` and `duration_seconds: 300` while driving a fixed
    # request count with no warm-up at all; the unary runs lasted 5–19 s. The
    # gate below read only the declaration and therefore could not tell.
    for run in runs:
        meta = run["meta"]
        warmup = meta.get("warmup_seconds", 0)
        if warmup < MIN_WARMUP_SECONDS:
            raise ReportError(
                f"{run['dir']}: warm-up {warmup}s is below the required {MIN_WARMUP_SECONDS}s"
            )
        if meta.get("warmup_performed") is not True:
            raise ReportError(
                f"{run['dir']}: the warm-up is declared but not recorded as performed; "
                "a JIT that never warmed makes a short run's latency meaningless"
            )
        declared = meta.get("duration_seconds", 0)
        if declared < MIN_DURATION_SECONDS:
            raise ReportError(
                f"{run['dir']}: declared duration {declared}s is below the required "
                f"{MIN_DURATION_SECONDS}s"
            )
        measured = meta.get("measured_seconds")
        if not isinstance(measured, (int, float)) or isinstance(measured, bool):
            raise ReportError(
                f"{run['dir']}: meta.json has no measured_seconds; the declared "
                "duration cannot be checked against what the run took"
            )
        # A run may overrun its window; finishing early means it was driven by a
        # request count, which is the defect this check exists for.
        if measured < declared * MIN_DURATION_FRACTION:
            raise ReportError(
                f"{run['dir']}: the run took {measured:.1f}s against a declared "
                f"{declared}s; it was not driven by the declared duration"
            )

    # Group by (runtime, scenario) and require five independent runs each.
    groups = {}
    for run in runs:
        key = (run["meta"]["runtime"], run["meta"]["scenario"])
        groups.setdefault(key, []).append(run)

    summaries = []
    for (runtime, scenario), members in sorted(groups.items()):
        if len(members) < REQUIRED_RUNS:
            raise ReportError(
                f"{runtime}/{scenario}: {len(members)} run(s); the protocol requires "
                f"five independent runs"
            )
        summary = _summarise(runtime, scenario, members)
        _assert_consistent(runtime, scenario, summary)
        summaries.append(summary)

    return {
        "root": root,
        "run_count": len(runs),
        "resources": json.loads(next(iter(envelopes))),
        "runs": summaries,
    }


def _assert_consistent(runtime, scenario, summary):
    """A group whose runs disagree is not a measurement, whatever its median.

    Five runs exist so the spread is visible. If throughput varies by more than
    a factor of two across them, the median describes neither the best run nor
    a stable system — it is an average of two different things. That has to be
    investigated, not summarised.
    """
    lo, hi = summary["throughput"]["range"]
    if lo > 0 and hi / lo > MAX_THROUGHPUT_SPREAD:
        raise ReportError(
            f"{runtime}/{scenario}: throughput spread is {hi / lo:.1f}x "
            f"({lo:.0f}–{hi:.0f} /s), above the {MAX_THROUGHPUT_SPREAD}x limit; "
            "the runs did not measure the same system"
        )


def _summarise(runtime, scenario, members):
    p99s = sorted(r["load"]["p99_ms"] for r in members)
    tputs = sorted(r["load"]["throughput"] for r in members)
    cpu = [s["cpu_percent"] for r in members for s in r["stats"]["samples"]]
    mem = [s["mem_bytes"] for r in members for s in r["stats"]["samples"]]
    # A group with no resource sample cannot report resource cost. Saying so is
    # better than a median of an empty list, which is an exception, not a number.
    if not cpu or not mem:
        raise ReportError(
            f"{runtime}/{scenario}: no docker-stats samples; resource cost unknown"
        )
    return {
        "runtime": runtime,
        "scenario": scenario,
        "count": len(members),
        "p99_ms": {
            "median": statistics.median(p99s),
            "range": [min(p99s), max(p99s)],
        },
        "throughput": {
            "median": statistics.median(tputs),
            "range": [min(tputs), max(tputs)],
        },
        "cpu_percent": {"median": statistics.median(cpu), "max": max(cpu)},
        "mem_bytes": {"median": statistics.median(mem), "max": max(mem)},
        "evidence": [
            {
                "run": os.path.basename(r["dir"]),
                "load": os.path.join(r["dir"], "load.json"),
                "summary": os.path.join(r["dir"], "load-summary.json"),
                "profile": r["profiles"][0],
                "correctness": os.path.join(r["dir"], "correctness.json"),
            }
            for r in members
        ],
    }


def render_markdown(result):
    lines = [
        "# Go/Java polyglot benchmark",
        "",
        f"Runs: {result['run_count']}. All runs passed the correctness gate, "
        "shared one resource envelope, and kept their profiles.",
        "",
        "## Resource envelope (identical for every run)",
        "",
        "```json",
        json.dumps(result["resources"], indent=2, sort_keys=True),
        "```",
        "",
        "## Results",
        "",
    ]
    for s in result["runs"]:
        lines += [
            f"### {s['runtime']} / {s['scenario']}",
            "",
            f"- runs: {s['count']}",
            f"- p99 latency median: {s['p99_ms']['median']:.2f} ms "
            f"(range {s['p99_ms']['range'][0]:.2f}–{s['p99_ms']['range'][1]:.2f})",
            f"- throughput median: {s['throughput']['median']:.1f} /s "
            f"(range {s['throughput']['range'][0]:.1f}–{s['throughput']['range'][1]:.1f})",
            f"- cpu median/max: {s['cpu_percent']['median']:.1f}% / {s['cpu_percent']['max']:.1f}%",
            f"- memory median/max: {s['mem_bytes']['median'] / 1048576:.0f} MB / "
            f"{s['mem_bytes']['max'] / 1048576:.0f} MB",
            "",
            "Evidence:",
            "",
        ]
        for e in s["evidence"]:
            lines.append(
                f"- `{e['run']}`: `{e['load']}`, `{e['summary']}`, "
                f"`{e['profile']}`, `{e['correctness']}`"
            )
        lines.append("")

    lines += [
        "## Interpretation",
        "",
        "These numbers describe resource and boundary behaviour under one fixed",
        "envelope. They are not a verdict: a faster Java runtime does not by itself",
        "justify rewriting the frozen R4 Go seckill path, and no result here changes",
        "that decision automatically.",
        "",
    ]
    return "\n".join(lines)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("run_dir", help="directory containing run-* subdirectories")
    parser.add_argument("--output", help="write the markdown report here")
    args = parser.parse_args(argv)

    try:
        result = build(args.run_dir)
    except ReportError as e:
        print(f"report: {e}", file=sys.stderr)
        return 1

    md = render_markdown(result)
    if args.output:
        with open(args.output, "w", encoding="utf-8") as f:
            f.write(md)
        print(f"wrote {args.output}")
    else:
        print(md)
    return 0


if __name__ == "__main__":
    sys.exit(main())
