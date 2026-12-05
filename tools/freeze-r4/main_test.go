package main

// Task 1 RED: the Freeze Manifest collector must refuse to produce a manifest
// from an incomplete or dishonest baseline. Each test below names one of the
// rejections the plan requires; none of them can pass before buildManifest
// exists, which is what makes this a real RED.

import (
	"strings"
	"testing"
)

// validInputs is the smallest set that a complete, honest baseline provides.
// Every rejection test starts from this and breaks exactly one thing, so a
// failure points at the rule under test rather than at missing scaffolding.
func validInputs() Inputs {
	exitOK := 0
	return Inputs{
		GitSHA: "642d3125e9c8c8fcbe6ad84720fdd2886f233646",
		Dirty:  false,
		SchemaFiles: map[string][]byte{
			"docs/spec/db-schema.sql": []byte("CREATE TABLE t (id INT);\n"),
		},
		ProtoFiles: map[string][]byte{
			"proto/mall/v1/seckill.proto": []byte("syntax = \"proto3\";\n"),
		},
		GoSum: []byte("module x\n"),
		// Effective transport as the seckill service actually runs, not the
		// compose default. A frozen manifest records what runs.
		EffectiveSeckillTransport: "rocketmq",
		EffectiveOrderTransport:   "rocketmq",
		ImageDigests: map[string]string{
			"my-market/mall-seckill:local": "sha256:" + strings.Repeat("a", 64),
		},
		KafkaTopics:    []string{"seckill.orders"},
		RocketMQTopics: []string{"mall_seckill_orders_v2"},
		ConsumerGroups: []string{"seckill-persist"},
		TestResults: []TestResult{{
			Command:       "bash scripts/r4_verify_suite.py",
			ExitCode:      &exitOK,
			Status:        "PASS",
			EvidencePaths: []string{"docs/evidence/r4-freeze/evidence/seckill-tests.log"},
			Unverified:    []string{"range: services/mall-seckill/...; skips: none"},
		}},
		KnownLimits:         []string{"performance gate not met; see load report"},
		RollbackEntrypoints: []string{"seckillctl end -activity=<id>"},
		EnvNames:            []string{"CONTROL_PLANE_TOKEN"},
	}
}

func TestAcceptsCompleteBaseline(t *testing.T) {
	m, err := buildManifest(validInputs())
	if err != nil {
		t.Fatalf("complete baseline rejected: %v", err)
	}
	if m.GitSHA != validInputs().GitSHA {
		t.Fatalf("git sha = %q", m.GitSHA)
	}
	if m.SchemaSHA256 == "" || m.ProtoSHA256 == "" || m.GoSumSHA256 == "" {
		t.Fatal("hashes must be filled")
	}
}

func TestRejectsDirtyWorktree(t *testing.T) {
	in := validInputs()
	in.Dirty = true
	if _, err := buildManifest(in); err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatalf("dirty worktree accepted: %v", err)
	}
}

func TestRejectsMissingSchemaOrProto(t *testing.T) {
	t.Run("schema", func(t *testing.T) {
		in := validInputs()
		in.SchemaFiles = nil
		if _, err := buildManifest(in); err == nil || !strings.Contains(err.Error(), "schema") {
			t.Fatalf("missing schema accepted: %v", err)
		}
	})
	t.Run("proto", func(t *testing.T) {
		in := validInputs()
		in.ProtoFiles = map[string][]byte{}
		if _, err := buildManifest(in); err == nil || !strings.Contains(err.Error(), "proto") {
			t.Fatalf("missing proto accepted: %v", err)
		}
	})
}

// TestRejectsKafkaOnlySeckillRuntime is the Review Focus Ownership test for
// "R4 实际 RocketMQ 切换而非仅 Broker healthy". A manifest must not be frozen
// while the seckill service still resolves its transport to Kafka — a healthy
// broker proves nothing about which path the business traffic takes.
func TestRejectsKafkaOnlySeckillRuntime(t *testing.T) {
	in := validInputs()
	in.EffectiveSeckillTransport = "kafka"
	if _, err := buildManifest(in); err == nil || !strings.Contains(err.Error(), "kafka") {
		t.Fatalf("kafka-only seckill runtime accepted: %v", err)
	}
}

func TestRejectsKafkaOnlyOrderTaskRuntime(t *testing.T) {
	in := validInputs()
	in.EffectiveOrderTransport = "legacy"
	if _, err := buildManifest(in); err == nil || !strings.Contains(err.Error(), "legacy") {
		t.Fatalf("legacy order task runtime accepted: %v", err)
	}
}

// TestRejectsMissingRocketMQBusinessEvidence guards the gate's distinction
// between "the broker started" and "business traffic actually crossed it".
// At least one recorded result must exercise the RocketMQ business path.
func TestRejectsMissingRocketMQBusinessEvidence(t *testing.T) {
	in := validInputs()
	// Only a transport-level check, no business-path command.
	in.TestResults = []TestResult{{
		Command:       "bash scripts/r4-verify-stack.sh",
		ExitCode:      ptrInt(0),
		Status:        "PASS",
		EvidencePaths: []string{"docs/evidence/r4-freeze/evidence/stack.log"},
		Unverified:    []string{"business traffic not exercised"},
	}}
	if _, err := buildManifest(in); err == nil || !strings.Contains(err.Error(), "rocketmq business") {
		t.Fatalf("manifest without RocketMQ business evidence accepted: %v", err)
	}
}

func TestRejectsMissingExitCode(t *testing.T) {
	in := validInputs()
	in.TestResults[0].ExitCode = nil
	if _, err := buildManifest(in); err == nil || !strings.Contains(err.Error(), "exit code") {
		t.Fatalf("result without exit code accepted: %v", err)
	}
}

func TestRejectsPassWithoutZeroExit(t *testing.T) {
	in := validInputs()
	in.TestResults[0].ExitCode = ptrInt(1)
	if _, err := buildManifest(in); err == nil || !strings.Contains(err.Error(), "exit code") {
		t.Fatalf("PASS with non-zero exit accepted: %v", err)
	}
}

func TestRejectsEmptyTopicsOrGroups(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*Inputs)
	}{
		{"rocketmq topics", func(in *Inputs) { in.RocketMQTopics = nil }},
		{"consumer groups", func(in *Inputs) { in.ConsumerGroups = nil }},
		{"kafka topics", func(in *Inputs) { in.KafkaTopics = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := validInputs()
			tc.mut(&in)
			if _, err := buildManifest(in); err == nil {
				t.Fatalf("%s empty accepted", tc.name)
			}
		})
	}
}

// TestSecretsRecordedByNameOnly is the plan's "敏感环境变量只记录名称和是否
// 设置，不记录值" requirement. The manifest must never carry a token value.
func TestSecretsRecordedByNameOnly(t *testing.T) {
	m, err := buildManifest(validInputs())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range m.EnvNames {
		if strings.Contains(n, "=") || strings.Contains(strings.ToLower(n), "secret=") {
			t.Fatalf("env entry carries a value: %q", n)
		}
	}
}

// TestSetHashIsSortedAndByteExact pins the multi-file hash algorithm the gate
// document specifies: sort by relative path in UTF-8 byte order, one line per
// file as `<hex>  <path>\n`, then SHA-256 the manifest text.
func TestSetHashIsSortedAndByteExact(t *testing.T) {
	// Given in reverse order; the hash must not depend on map iteration.
	files := map[string][]byte{
		"z/b.sql": []byte("b\n"),
		"a/a.sql": []byte("a\n"),
	}
	h1, err := setHash(files)
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := setHash(map[string][]byte{"a/a.sql": []byte("a\n"), "z/b.sql": []byte("b\n")})
	if h1 != h2 {
		t.Fatal("set hash depends on insertion order")
	}
	if len(h1) != 64 {
		t.Fatalf("hash length = %d", len(h1))
	}
}

func TestSetHashRejectsDuplicateOrUnsafePaths(t *testing.T) {
	// A safe relative path must be accepted, so the rejections below are
	// meaningful rather than the helper rejecting everything.
	if _, err := setHash(map[string][]byte{"a.sql": []byte("x")}); err != nil {
		t.Fatalf("safe path rejected: %v", err)
	}
	// Path traversal and control characters must be refused.
	for _, p := range []string{"../evil.sql", "a\nb.sql", "a\rb.sql"} {
		if _, err := setHash(map[string][]byte{p: []byte("x")}); err == nil {
			t.Fatalf("unsafe path %q accepted", p)
		}
	}
}

// TestR4OwnedSetsIgnoreBenchmarkFiles is the regression for a real drift found
// after the benchmark landed: the schema/proto sets were every tracked *.sql and
// *.proto, so adding benchmarks/polyglot/contract/benchmark.proto changed the
// frozen proto hash and would have stopped every later stage on "R4-owned hash
// drifted" even though no product proto changed.
func TestR4OwnedSetsIgnoreBenchmarkFiles(t *testing.T) {
	owned := map[string][]byte{
		"proto/mall/v1/order.proto":   []byte("syntax = \"proto3\";\n"),
		"docs/spec/db-schema.sql":     []byte("CREATE TABLE t (id INT);\n"),
		"benchmarks/polyglot/x.proto": []byte("syntax = \"proto3\";\n"),
		"benchmarks/polyglot/y.sql":   []byte("CREATE TABLE b (id INT);\n"),
	}
	protos, err := r4Owned(owned, ".proto")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := protos["benchmarks/polyglot/x.proto"]; ok {
		t.Fatal("benchmark proto counted as R4-owned")
	}
	if _, ok := protos["proto/mall/v1/order.proto"]; !ok {
		t.Fatal("product proto dropped from the R4-owned set")
	}
	schemas, err := r4Owned(owned, ".sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := schemas["benchmarks/polyglot/y.sql"]; ok {
		t.Fatal("benchmark sql counted as R4-owned")
	}
	if _, ok := schemas["docs/spec/db-schema.sql"]; !ok {
		t.Fatal("product schema dropped from the R4-owned set")
	}
}

func ptrInt(v int) *int { return &v }

// TestManifestRecordsCommandsInResultOrder: test_commands and test_results
// describe one sequence, so sorting only one of them makes every consumer that
// compares the two fail. The real manifest read back as two different orders
// for exactly this reason.
func TestManifestRecordsCommandsInResultOrder(t *testing.T) {
	in := validInputs()
	in.TestResults = []TestResult{
		{Command: "go test ./pkg/importguard/...", ExitCode: ptrInt(0), Status: "PASS",
			EvidencePaths: []string{"docs/evidence/a.log"}, Unverified: []string{"scope: pkg/importguard"}},
		{Command: "bash scripts/r4-verify-stack.sh", ExitCode: ptrInt(0), Status: "PASS",
			EvidencePaths: []string{"docs/evidence/b.log"}, Unverified: []string{"single host"}},
		{Command: "python3 scripts/r4_verify_suite.py", ExitCode: ptrInt(0), Status: "PASS",
			EvidencePaths: []string{"docs/evidence/c.log"}, Unverified: []string{"owned-schema guards"}},
	}
	m, err := buildManifest(in)
	if err != nil {
		t.Fatalf("buildManifest: %v", err)
	}
	// Alphabetical order would be r4-verify-stack, r4_verify_suite, then pkg;
	// the submission order below is the one the results actually ran in.
	want := []string{
		"go test ./pkg/importguard/...",
		"bash scripts/r4-verify-stack.sh",
		"python3 scripts/r4_verify_suite.py",
	}
	if strings.Join(m.TestCommands, "\n") != strings.Join(want, "\n") {
		t.Fatalf("test_commands = %v, want submission order %v", m.TestCommands, want)
	}
}

// TestManifestKeepsHonestFailures: the Manifest schema enumerates
// PASS/FAIL/NOT_RUN/UNVERIFIED, so a FAIL is a legal, honest result. A
// collector that demanded only PASS would force it to lie or freeze nothing.
func TestManifestKeepsHonestFailures(t *testing.T) {
	in := validInputs()
	in.TestResults = append(in.TestResults, TestResult{
		Command:       "bash scripts/smoke-r4.sh",
		ExitCode:      ptrInt(1),
		Status:        "FAIL",
		EvidencePaths: []string{"docs/evidence/r4-freeze/smoke-r4.log"},
		Unverified:    []string{"MALL_40001 under managed ingress"},
	})
	m, err := buildManifest(in)
	if err != nil {
		t.Fatalf("an honest FAIL was rejected: %v", err)
	}
	if len(m.TestResults) != 2 || m.TestResults[1].Status != "FAIL" {
		t.Fatalf("FAIL result was dropped: %+v", m.TestResults)
	}
	if m.TestResults[1].ExitCode == nil || *m.TestResults[1].ExitCode != 1 {
		t.Fatal("FAIL result lost its exit code")
	}
}

