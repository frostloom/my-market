// Command freeze-r4 produces and validates the R4 Freeze Manifest.
//
// The manifest is the contract later plans consume: it binds the merged SHA,
// the SQL/Proto/go.sum hashes, the image digests, the Topic and Consumer Group
// names, the test commands with their real exit codes, and the known limits.
// It refuses to freeze a baseline that is incomplete or that misrepresents
// which transport the business traffic actually takes.
//
// Usage:
//
//	go run ./tools/freeze-r4 --output docs/evidence/r4-freeze/manifest.json
//
// The collector reads everything from the working tree and git; it does not
// boot containers or run tests itself. Test results are supplied through
// --results (a JSON file of observed runs), so a frozen manifest can only ever
// record evidence someone actually gathered.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Manifest mirrors docs/architecture/migrations/r4-freeze-manifest.schema.json.
// Field order and names are fixed by that schema; keep them in sync.
type Manifest struct {
	GitSHA              string            `json:"git_sha"`
	SchemaSHA256        string            `json:"schema_sha256"`
	ProtoSHA256         string            `json:"proto_sha256"`
	GoSumSHA256         string            `json:"go_sum_sha256"`
	DockerImageDigests  map[string]string `json:"docker_image_digests"`
	KafkaTopics         []string          `json:"kafka_topics"`
	RocketMQTopics      []string          `json:"rocketmq_topics"`
	ConsumerGroups      []string          `json:"consumer_groups"`
	TestCommands        []string          `json:"test_commands"`
	TestResults         []TestResult      `json:"test_results"`
	KnownLimits         []string          `json:"known_limits"`
	RollbackEntrypoints []string          `json:"rollback_entrypoints"`
	// EnvNames is not part of the schema's required set; it is carried in the
	// companion README so the schema's additionalProperties:false still holds.
	EnvNames []string `json:"-"`
}

// TestResult is one observed command and its outcome. ExitCode is a pointer so
// NOT_RUN can be represented as null rather than a misleading zero.
type TestResult struct {
	Command       string   `json:"command"`
	ExitCode      *int     `json:"exit_code"`
	Status        string   `json:"status"`
	EvidencePaths []string `json:"evidence_paths"`
	Unverified    []string `json:"unverified"`
}

// Inputs is everything buildManifest needs. Separating it from collection lets
// the rejection rules be tested without touching git or the filesystem.
type Inputs struct {
	GitSHA                    string
	Dirty                     bool
	SchemaFiles               map[string][]byte
	ProtoFiles                map[string][]byte
	GoSum                     []byte
	EffectiveSeckillTransport string
	EffectiveOrderTransport   string
	ImageDigests              map[string]string
	KafkaTopics               []string
	RocketMQTopics            []string
	ConsumerGroups            []string
	TestResults               []TestResult
	KnownLimits               []string
	RollbackEntrypoints       []string
	EnvNames                  []string
}

// rocketMQBusinessMarkers are substrings that identify a command which actually
// exercises the RocketMQ business path (as opposed to a stack boot or a
// transport-level diagnostic). At least one recorded PASS must match.
var rocketMQBusinessMarkers = []string{
	"r4_verify_suite",
	"r4_verify_order_worker",
	"smoke-r4",
	"TestTask4bRealIndependentWorker",
}

// buildManifest validates the inputs and assembles the manifest. It returns an
// error rather than a partial manifest so a caller can never write a manifest
// that silently omits a required piece.
func buildManifest(in Inputs) (Manifest, error) {
	if in.Dirty {
		return Manifest{}, errors.New("refusing to freeze: working tree is dirty")
	}
	if len(in.SchemaFiles) == 0 {
		return Manifest{}, errors.New("refusing to freeze: no schema files")
	}
	if len(in.ProtoFiles) == 0 {
		return Manifest{}, errors.New("refusing to freeze: no proto files")
	}
	if len(in.GoSum) == 0 {
		return Manifest{}, errors.New("refusing to freeze: empty go.sum")
	}
	// The frozen baseline must record the transport business traffic actually
	// takes. Kafka-only or legacy seckill is a fail-closed rejection: a healthy
	// broker does not prove the switch, and freezing would certify the wrong path.
	if strings.EqualFold(in.EffectiveSeckillTransport, "kafka") || in.EffectiveSeckillTransport == "" {
		return Manifest{}, fmt.Errorf("refusing to freeze: seckill runtime is kafka-only (%q)", in.EffectiveSeckillTransport)
	}
	if strings.EqualFold(in.EffectiveOrderTransport, "legacy") || in.EffectiveOrderTransport == "" {
		return Manifest{}, fmt.Errorf("refusing to freeze: order task runtime is legacy (%q)", in.EffectiveOrderTransport)
	}
	if len(in.ImageDigests) == 0 {
		return Manifest{}, errors.New("refusing to freeze: no image digests")
	}
	if len(in.KafkaTopics) == 0 {
		return Manifest{}, errors.New("refusing to freeze: no kafka topics")
	}
	if len(in.RocketMQTopics) == 0 {
		return Manifest{}, errors.New("refusing to freeze: no rocketmq topics")
	}
	if len(in.ConsumerGroups) == 0 {
		return Manifest{}, errors.New("refusing to freeze: no consumer groups")
	}
	if len(in.TestResults) == 0 {
		return Manifest{}, errors.New("refusing to freeze: no test results")
	}

	commands := make([]string, 0, len(in.TestResults))
	sawRocketMQBusiness := false
	for i, r := range in.TestResults {
		if strings.TrimSpace(r.Command) == "" {
			return Manifest{}, fmt.Errorf("test result %d has no command", i)
		}
		if r.ExitCode == nil {
			return Manifest{}, fmt.Errorf("test result %d (%s) has no exit code", i, r.Command)
		}
		switch r.Status {
		case "PASS":
			if *r.ExitCode != 0 {
				return Manifest{}, fmt.Errorf("test result %d (%s) is PASS but exit code is %d", i, r.Command, *r.ExitCode)
			}
		case "FAIL":
			if *r.ExitCode == 0 {
				return Manifest{}, fmt.Errorf("test result %d (%s) is FAIL but exit code is 0", i, r.Command)
			}
		case "NOT_RUN", "UNVERIFIED":
			// Exit code may be anything but is usually 0; status carries the meaning.
		default:
			return Manifest{}, fmt.Errorf("test result %d has unknown status %q", i, r.Status)
		}
		if len(r.EvidencePaths) == 0 {
			return Manifest{}, fmt.Errorf("test result %d (%s) has no evidence path", i, r.Command)
		}
		if len(r.Unverified) == 0 {
			return Manifest{}, fmt.Errorf("test result %d (%s) does not state what is unverified", i, r.Command)
		}
		commands = append(commands, r.Command)
		if r.Status == "PASS" && matchesRocketMQBusiness(r.Command) {
			sawRocketMQBusiness = true
		}
	}
	if !sawRocketMQBusiness {
		return Manifest{}, errors.New("refusing to freeze: no PASS result exercises the rocketmq business path")
	}
	if len(in.KnownLimits) == 0 {
		return Manifest{}, errors.New("refusing to freeze: known_limits must be non-empty")
	}
	if len(in.RollbackEntrypoints) == 0 {
		return Manifest{}, errors.New("refusing to freeze: no rollback entrypoints")
	}
	if !isHex40(in.GitSHA) {
		return Manifest{}, fmt.Errorf("git sha %q is not a 40-hex commit", in.GitSHA)
	}

	schemaHash, err := setHash(in.SchemaFiles)
	if err != nil {
		return Manifest{}, fmt.Errorf("schema set hash: %w", err)
	}
	protoHash, err := setHash(in.ProtoFiles)
	if err != nil {
		return Manifest{}, fmt.Errorf("proto set hash: %w", err)
	}
	goSumHash := sha256Hex(in.GoSum)

	for k, v := range in.ImageDigests {
		if !strings.HasPrefix(v, "sha256:") || len(v) != len("sha256:")+64 {
			return Manifest{}, fmt.Errorf("image %s digest %q is not a sha256 digest", k, v)
		}
	}

	return Manifest{
		GitSHA:              in.GitSHA,
		SchemaSHA256:        schemaHash,
		ProtoSHA256:         protoHash,
		GoSumSHA256:         goSumHash,
		DockerImageDigests:  in.ImageDigests,
		KafkaTopics:         sortedUnique(in.KafkaTopics),
		RocketMQTopics:      sortedUnique(in.RocketMQTopics),
		ConsumerGroups:      sortedUnique(in.ConsumerGroups),
		TestCommands:        sortedUnique(commands),
		TestResults:         in.TestResults,
		KnownLimits:         in.KnownLimits,
		RollbackEntrypoints: in.RollbackEntrypoints,
		EnvNames:            sortedUnique(in.EnvNames),
	}, nil
}

func matchesRocketMQBusiness(cmd string) bool {
	for _, m := range rocketMQBusinessMarkers {
		if strings.Contains(cmd, m) {
			return true
		}
	}
	return false
}

// setHash implements the gate document's multi-file algorithm: sort relative
// paths by UTF-8 byte order, emit `<hex>  <path>\n` per file, SHA-256 the
// concatenation. Paths must be relative, free of CR/LF, and must not traverse.
func setHash(files map[string][]byte) (string, error) {
	if len(files) == 0 {
		return "", errors.New("empty file set")
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		if strings.ContainsAny(p, "\r\n") {
			return "", fmt.Errorf("path contains CR/LF: %q", p)
		}
		if filepath.IsAbs(p) || strings.HasPrefix(p, "..") || strings.Contains(p, "..") {
			return "", fmt.Errorf("path is not a safe relative path: %q", p)
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b strings.Builder
	for _, p := range paths {
		b.WriteString(sha256Hex(files[p]))
		b.WriteString("  ")
		b.WriteString(p)
		b.WriteString("\n")
	}
	return sha256Hex([]byte(b.String())), nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func sortedUnique(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func isHex40(s string) bool {
	if len(s) != 40 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// ---- collection (git + filesystem) ----

// collect gathers the Inputs from the working tree. Test results and env names
// come from a side file so this function never fabricates evidence.
func collect(root, resultsPath string) (Inputs, error) {
	in := Inputs{}

	sha, err := git(root, "rev-parse", "HEAD")
	if err != nil {
		return in, fmt.Errorf("git rev-parse: %w", err)
	}
	in.GitSHA = strings.TrimSpace(sha)

	status, err := git(root, "status", "--porcelain")
	if err != nil {
		return in, fmt.Errorf("git status: %w", err)
	}
	in.Dirty = strings.TrimSpace(status) != ""

	allSQL, err := collectFiles(root, ".sql")
	if err != nil {
		return in, err
	}
	schema, err := r4Owned(allSQL, ".sql")
	if err != nil {
		return in, err
	}
	in.SchemaFiles = schema

	allProto, err := collectFiles(root, ".proto")
	if err != nil {
		return in, err
	}
	proto, err := r4Owned(allProto, ".proto")
	if err != nil {
		return in, err
	}
	in.ProtoFiles = proto

	goSum, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		return in, fmt.Errorf("read go.sum: %w", err)
	}
	in.GoSum = goSum

	if resultsPath == "" {
		return in, errors.New("--results is required: freeze needs observed test evidence, not a guess")
	}
	raw, err := os.ReadFile(resultsPath)
	if err != nil {
		return in, fmt.Errorf("read results: %w", err)
	}
	var res struct {
		EffectiveSeckillTransport string            `json:"effective_seckill_transport"`
		EffectiveOrderTransport   string            `json:"effective_order_transport"`
		ImageDigests              map[string]string `json:"image_digests"`
		KafkaTopics               []string          `json:"kafka_topics"`
		RocketMQTopics            []string          `json:"rocketmq_topics"`
		ConsumerGroups            []string          `json:"consumer_groups"`
		TestResults               []TestResult      `json:"test_results"`
		KnownLimits               []string          `json:"known_limits"`
		RollbackEntrypoints       []string          `json:"rollback_entrypoints"`
		EnvNames                  []string          `json:"env_names"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return in, fmt.Errorf("parse results: %w", err)
	}
	in.EffectiveSeckillTransport = res.EffectiveSeckillTransport
	in.EffectiveOrderTransport = res.EffectiveOrderTransport
	in.ImageDigests = res.ImageDigests
	in.KafkaTopics = res.KafkaTopics
	in.RocketMQTopics = res.RocketMQTopics
	in.ConsumerGroups = res.ConsumerGroups
	in.TestResults = res.TestResults
	in.KnownLimits = res.KnownLimits
	in.RollbackEntrypoints = res.RollbackEntrypoints
	in.EnvNames = res.EnvNames
	return in, nil
}

// benchmarkPrefix is the tree the polyglot experiment owns. Its proto and SQL
// are not part of the R4 baseline: counting them would make the frozen hash
// drift every time the experiment adds a file, and the freeze exists precisely
// to detect drift in product contracts.
const benchmarkPrefix = "benchmarks/"

// r4Owned keeps only the paths outside benchmarks/. It is the filter both the
// proto and schema sets go through, so a benchmark file can never enter the
// frozen hash. ext only labels errors; the caller already selected by extension.
func r4Owned(files map[string][]byte, ext string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(files))
	for p, b := range files {
		if strings.HasPrefix(p, benchmarkPrefix) {
			continue
		}
		out[p] = b
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("r4Owned(%s): no R4-owned files", ext)
	}
	return out, nil
}

// collectFiles walks the git-tracked files ending in ext and returns their bytes
// keyed by repo-relative path. Using git ls-files keeps untracked scratch out.
func collectFiles(root, ext string) (map[string][]byte, error) {
	out, err := git(root, "ls-files", "*"+ext)
	if err != nil {
		return nil, fmt.Errorf("git ls-files %s: %w", ext, err)
	}
	files := map[string][]byte{}
	for _, p := range strings.Split(strings.TrimSpace(out), "\n") {
		if p == "" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, p))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		files[p] = b
	}
	return files, nil
}

func git(root string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", err
	}
	return string(out), nil
}

func main() {
	output := flag.String("output", "", "path to write the manifest (required)")
	root := flag.String("root", ".", "repository root")
	results := flag.String("results", "", "path to the observed-results JSON (required)")
	flag.Parse()

	if *output == "" {
		fmt.Fprintln(os.Stderr, "--output is required")
		os.Exit(2)
	}
	in, err := collect(*root, *results)
	if err != nil {
		fmt.Fprintf(os.Stderr, "collect: %v\n", err)
		os.Exit(1)
	}
	m, err := buildManifest(in)
	if err != nil {
		fmt.Fprintf(os.Stderr, "freeze refused: %v\n", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(filepath.Dir(*output), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir: %v\n", err)
		os.Exit(1)
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "marshal: %v\n", err)
		os.Exit(1)
	}
	b = append(b, '\n')
	if err := os.WriteFile(*output, b, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %s (git_sha=%s)\n", *output, m.GitSHA)
}
