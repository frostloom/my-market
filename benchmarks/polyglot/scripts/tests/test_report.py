"""RED first: the report must refuse to draw a conclusion from evidence that
cannot support one.

Every test here names a way a benchmark result becomes dishonest — too few
runs, picking the best one, hiding a failed run, comparing two runtimes that
were not given the same resources, reporting throughput whose correctness gate
failed, or omitting the profile that makes a number explainable. The reporter's
job is to fail closed on all of them.

Run: python3 -m unittest benchmarks.polyglot.scripts.tests.test_report -v
"""

import json
import os
import shutil
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

import report  # noqa: E402


RESOURCES = {
    "cpus": 2,
    "memory_mb": 1024,
    "pids_limit": 512,
    "redis_pool": 32,
    "mysql_max_open": 32,
    "mysql_max_idle": 32,
    "connect_ms": 2000,
    "request_ms": 5000,
    "stream_ms": 30000,
    "log_level": "info",
    "metrics_enabled": True,
}


def make_run(root, index, *, runtime="go", scenario="lua_admission",
             p99=10.0, throughput=1000.0, correctness=True,
             resources=None, profile=True, warmup_seconds=120,
             duration_seconds=300, status="ok", measured_seconds=300.0,
             warmup_performed=True):
    """Writes one run directory in the shape run-suite.py produces."""
    run_dir = os.path.join(root, f"run-{index}")
    os.makedirs(run_dir)

    meta = {
        "run_id": f"{runtime}-{scenario}-{index}",
        "runtime": runtime,
        "scenario": scenario,
        "status": status,
        "git_sha": "642d3125e9c8c8fcbe6ad84720fdd2886f233646",
        "image_digest": "sha256:" + "a" * 64,
        "started_at": "2026-12-05T10:00:00Z",
        "warmup_seconds": warmup_seconds,
        "warmup_performed": warmup_performed,
        "duration_seconds": duration_seconds,
        # What the run actually took, as opposed to what the protocol asks for.
        "measured_seconds": measured_seconds,
        "resources": resources or dict(RESOURCES),
        "dependencies": {
            "redis": "redis:7-alpine",
            "mysql": "mysql:8.0.40",
            "rocketmq": "rocketmq:5.5.1",
        },
    }
    _write_json(os.path.join(run_dir, "meta.json"), meta)

    _write_json(os.path.join(run_dir, "correctness.json"), {
        "scenario": scenario,
        "passed": correctness,
        "checks": [
            {"name": "exactly_one_ok", "passed": correctness},
            {"name": "stock_conserved", "passed": correctness},
        ],
    })

    # The normalised summary run-suite.py produces, and beside it the raw
    # load-generator output kept verbatim as evidence.
    _write_json(os.path.join(run_dir, "load-summary.json"), {
        "tool": "k6" if scenario != "order_query" else "ghz",
        "p50_ms": p99 * 0.3,
        "p95_ms": p99 * 0.7,
        "p99_ms": p99,
        "throughput": throughput,
        "requests": int(throughput * duration_seconds),
        "errors": 0,
    })
    _write_json(os.path.join(run_dir, "load.json"), {"tool": "ghz", "raw": True})

    _write_json(os.path.join(run_dir, "docker-stats.json"), {
        "samples": [
            {"cpu_percent": 40.0, "mem_bytes": 200 * 1024 * 1024},
            {"cpu_percent": 55.0, "mem_bytes": 210 * 1024 * 1024},
        ]
    })

    if profile:
        # A pprof for Go, a JFR recording for Java — the run's own, not a
        # placeholder, so the report can name the file.
        name = "cpu.pprof" if runtime.startswith("go") else "recording.jfr"
        with open(os.path.join(run_dir, name), "wb") as f:
            f.write(b"\x00profile")

    return run_dir


def _set_meta(run_dir, **fields):
    path = os.path.join(run_dir, "meta.json")
    with open(path, encoding="utf-8") as f:
        meta = json.load(f)
    meta.update(fields)
    _write_json(path, meta)


def _write_json(path, obj):
    with open(path, "w", encoding="utf-8") as f:
        json.dump(obj, f)


class ReportTest(unittest.TestCase):

    def setUp(self):
        self.root = tempfile.mkdtemp(prefix="bench-report-")
        self.addCleanup(shutil.rmtree, self.root, True)

    def group(self, **overrides):
        """Five independent runs of one runtime/scenario, the required minimum."""
        for i in range(1, 6):
            opts = dict(overrides)
            # Vary latency a little so median and range are meaningful.
            opts.setdefault("p99", 10.0 + i)
            make_run(self.root, i, **opts)

    def test_requires_all_five_runs_and_reports_median_range(self):
        self.group()
        r = report.build(self.root)
        summary = r["runs"][0]
        self.assertEqual(5, summary["count"])
        self.assertEqual(13.0, summary["p99_ms"]["median"])
        self.assertEqual([11.0, 15.0], summary["p99_ms"]["range"])

    def test_rejects_fewer_than_five_runs(self):
        for i in range(1, 5):
            make_run(self.root, i)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("five", str(ctx.exception).lower())

    def test_rejects_mixed_resources(self):
        self.group()
        # One run got half the memory: the comparison is no longer fair.
        bad = dict(RESOURCES)
        bad["memory_mb"] = 512
        make_run(self.root, 6, resources=bad)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("resource", str(ctx.exception).lower())

    def test_rejects_failed_correctness_gate(self):
        self.group()
        make_run(self.root, 6, correctness=False)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("correctness", str(ctx.exception).lower())

    def test_rejects_missing_profile(self):
        for i in range(1, 6):
            make_run(self.root, i, profile=False)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("profile", str(ctx.exception).lower())

    def test_rejects_too_short_warmup(self):
        self.group(warmup_seconds=10)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("warm", str(ctx.exception).lower())

    def test_rejects_best_only_summary(self):
        # A hand-written summary that kept only the fastest run must not be
        # accepted as if it covered five.
        self.group()
        with open(os.path.join(self.root, "run-1", "meta.json"), encoding="utf-8") as f:
            meta = json.load(f)
        meta["status"] = "dropped"
        meta["drop_reason"] = "slowest"
        _write_json(os.path.join(self.root, "run-1", "meta.json"), meta)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("dropped", str(ctx.exception).lower())

    def test_rejects_hidden_failed_run(self):
        self.group()
        # A run that errored is still a run. Deleting it would be cherry-picking.
        make_run(self.root, 6, status="error")
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("status", str(ctx.exception).lower())

    def test_separates_runtimes_into_their_own_groups(self):
        self.group()
        for i in range(1, 6):
            make_run(self.root, 10 + i, runtime="java-virtual", p99=8.0 + i)
        r = report.build(self.root)
        self.assertEqual(2, len(r["runs"]))
        runtimes = {s["runtime"] for s in r["runs"]}
        self.assertEqual({"go", "java-virtual"}, runtimes)

    def test_markdown_names_the_raw_evidence(self):
        self.group()
        md = report.render_markdown(report.build(self.root))
        self.assertIn("lua_admission", md)
        self.assertIn("median", md.lower())
        # The report must point back at the files it summarised.
        self.assertIn("load-summary.json", md)

    def test_markdown_never_claims_a_winner(self):
        self.group()
        for i in range(1, 6):
            make_run(self.root, 10 + i, runtime="java-virtual", p99=1.0 + i)
        md = report.render_markdown(report.build(self.root))
        # The plan is explicit: a faster Java does not trigger an R4 rewrite.
        self.assertNotIn("should rewrite", md.lower())
        self.assertNotIn("winner", md.lower())


if __name__ == "__main__":
    unittest.main()


class RunSuiteShapeTest(unittest.TestCase):
    """run-suite.py writes the directories; report.py must read them as they are.

    The two scripts have to agree on file names and field names, and neither
    test alone would catch a rename. This drives the real writer path through
    the same helpers run-suite.py uses.
    """

    def test_report_accepts_what_run_suite_writes(self):
        import importlib.util

        here = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
        spec = importlib.util.spec_from_file_location(
            "run_suite", os.path.join(here, "run-suite.py"))
        run_suite = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(run_suite)

        root = tempfile.mkdtemp(prefix="bench-shape-")
        self.addCleanup(shutil.rmtree, root, True)
        for i in range(1, 6):
            run_dir = os.path.join(root, f"run-{i}")
            os.makedirs(run_dir)
            run_suite._write_json(os.path.join(run_dir, "meta.json"), {
                "run_id": f"go-lua_admission-{i}",
                "runtime": "go",
                "scenario": "lua_admission",
                "status": "ok",
                "git_sha": "642d3125e9c8c8fcbe6ad84720fdd2886f233646",
                "image_digest": "sha256:" + "b" * 64,
                "started_at": "2026-12-05T10:00:00Z",
                "warmup_seconds": run_suite.WARMUP_SECONDS,
                "warmup_performed": True,
                "duration_seconds": run_suite.DURATION_SECONDS,
                "measured_seconds": float(run_suite.DURATION_SECONDS),
                "resources": run_suite._resources(),
                "dependencies": {"redis": "redis:7-alpine"},
            })
            run_suite._write_json(os.path.join(run_dir, "correctness.json"),
                                  {"scenario": "lua_admission", "passed": True,
                                   "checks": [{"name": "suite", "passed": True}]})
            run_suite._write_json(os.path.join(run_dir, "load-summary.json"),
                                  {"tool": "ghz", "p50_ms": 1.0, "p95_ms": 2.0,
                                   "p99_ms": 3.0 + i, "throughput": 1000.0 + i,
                                   "requests": 1000, "errors": 0})
            # run-suite.py always writes the raw generator output beside the
            # summary; the report now requires it to be present and to agree.
            run_suite._write_json(os.path.join(run_dir, "load.json"),
                                  {"count": 1000, "rps": 1000.0 + i})
            run_suite._write_json(os.path.join(run_dir, "docker-stats.json"),
                                  {"samples": [{"cpu_percent": 40.0,
                                                "mem_bytes": 1024 * 1024}]})
            with open(os.path.join(run_dir, "cpu.pprof"), "wb") as f:
                f.write(b"\x00")

        result = report.build(root)
        self.assertEqual(5, result["runs"][0]["count"])
        self.assertEqual(run_suite._resources(), result["resources"])


class FailedLoadTest(unittest.TestCase):
    """A run whose requests all errored measured nothing, whatever its tests said."""

    def setUp(self):
        self.root = tempfile.mkdtemp(prefix="bench-failed-load-")
        self.addCleanup(shutil.rmtree, self.root, True)

    def test_rejects_run_where_every_request_failed(self):
        for i in range(1, 6):
            d = make_run(self.root, i)
            path = os.path.join(d, "load-summary.json")
            with open(path, encoding="utf-8") as f:
                summary = json.load(f)
            summary["errors"] = summary["requests"] * 2
            summary["p99_ms"] = 0.0
            _write_json(path, summary)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("every request failed", str(ctx.exception).lower())


class ProtocolTest(unittest.TestCase):
    """The declared protocol must be the performed one.

    run-suite.py used to write `warmup_seconds: 120` and `duration_seconds: 300`
    into every meta.json while running neither: it drove ghz by a fixed request
    count, so the unary runs lasted 5–19 s and the stream runs 15–25 s, with no
    warm-up at all. The report's gate read the declared field, so it could not
    tell. JVM JIT warm-up is exactly what a short run hides, which made the
    admission gap an upper bound on Go's advantage rather than a measurement.

    These tests pin the two ways that can regress: a declared duration the run
    did not take, and a warm-up that is declared but not performed.
    """

    def setUp(self):
        self.root = tempfile.mkdtemp(prefix="bench-protocol-")
        self.addCleanup(shutil.rmtree, self.root, True)

    def test_rejects_run_that_finished_long_before_its_declared_duration(self):
        for i in range(1, 6):
            d = make_run(self.root, i)
            if i == 1:
                # A 300 s declaration over a run that lasted 12 s: the shape the
                # old fixed-request-count driver produced.
                _set_meta(d, measured_seconds=12.0)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("duration", str(ctx.exception).lower())

    def test_rejects_a_declared_warmup_that_was_not_performed(self):
        for i in range(1, 6):
            d = make_run(self.root, i)
            if i == 1:
                # The declaration is the protocol's (120 s), so only the
                # performed-flag check can catch this. The old driver wrote
                # exactly this shape: a plausible warmup_seconds with no
                # warm-up ever run.
                _set_meta(d, warmup_seconds=120, warmup_performed=False)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("warm-up", str(ctx.exception).lower())

    def test_rejects_a_declared_duration_shorter_than_the_protocol(self):
        for i in range(1, 6):
            d = make_run(self.root, i, duration_seconds=30, measured_seconds=30.0)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("duration", str(ctx.exception).lower())

    def test_accepts_a_run_that_kept_the_protocol(self):
        for i in range(1, 6):
            make_run(self.root, i, duration_seconds=300, measured_seconds=301.5)
        report.build(self.root)  # must not raise


class RawEvidenceTest(unittest.TestCase):
    """The raw load file and the summary beside it must describe the same run.

    run-suite.py computes the summary in-process from ghz's stdout and writes the
    raw file separately. Nothing compared them, so a run whose raw file was
    overwritten by an earlier invocation (a reused --output path) passed the gate
    silently: reports/2026-12-05/java-virtual-stream/run-1/load.json recorded
    200 000 requests at concurrency 128 while its load-summary.json and
    command.txt recorded 5 000 at concurrency 32.

    The summary is what the report reads, so that one run's median came from a
    number whose own evidence contradicted it. This is the check that would have
    caught it.
    """

    def setUp(self):
        self.root = tempfile.mkdtemp(prefix="bench-raw-")
        self.addCleanup(shutil.rmtree, self.root, True)

    def _rewrite_raw(self, run_dir, **fields):
        path = os.path.join(run_dir, "load.json")
        with open(path, encoding="utf-8") as f:
            raw = json.load(f)
        raw.update(fields)
        _write_json(path, raw)

    def test_rejects_raw_file_that_disagrees_with_its_summary(self):
        for i in range(1, 6):
            d = make_run(self.root, i)
            if i == 1:
                # The real defect: the raw file is from a different, much
                # larger run than the one the summary describes.
                self._rewrite_raw(d, count=200000, rps=1000.0)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("raw", str(ctx.exception).lower())

    def test_rejects_a_missing_raw_file(self):
        for i in range(1, 6):
            d = make_run(self.root, i)
            if i == 1:
                os.remove(os.path.join(d, "load.json"))
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("load.json", str(ctx.exception).lower())

    def test_rejects_raw_that_is_not_json(self):
        for i in range(1, 6):
            d = make_run(self.root, i)
            if i == 1:
                with open(os.path.join(d, "load.json"), "w", encoding="utf-8") as f:
                    f.write("truncated")
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("raw", str(ctx.exception).lower())

    def test_accepts_raw_that_matches(self):
        for i in range(1, 6):
            d = make_run(self.root, i)
            summary_path = os.path.join(d, "load-summary.json")
            with open(summary_path, encoding="utf-8") as f:
                summary = json.load(f)
            # ghz's own field names, which is what the raw file really holds.
            self._rewrite_raw(d, count=summary["requests"], rps=summary["throughput"])
        report.build(self.root)  # must not raise


class OutlierTest(unittest.TestCase):
    """A median hides a group whose runs disagreed. The report must not hide it.

    A range of 1k–50k /s is not a measurement of anything: either the stack was
    unstable or one run was not comparable. Reporting the median as if it were
    the group's throughput would be the "pick the best run" failure with extra
    steps.
    """

    def setUp(self):
        self.root = tempfile.mkdtemp(prefix="bench-outlier-")
        self.addCleanup(shutil.rmtree, self.root, True)

    def test_flags_group_whose_runs_disagree(self):
        for i, tput in enumerate([1000, 1000, 1000, 1000, 50000], 1):
            make_run(self.root, i, throughput=tput)
        with self.assertRaises(report.ReportError) as ctx:
            report.build(self.root)
        self.assertIn("spread", str(ctx.exception).lower())

    def test_accepts_a_tight_group(self):
        for i in range(1, 6):
            make_run(self.root, i, throughput=1000 + i)
        report.build(self.root)  # must not raise
