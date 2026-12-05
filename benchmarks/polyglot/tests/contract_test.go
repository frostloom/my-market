package tests

// Task 2 contract: the Go and Java benchmark adapters must run under identical
// resources, dependencies and features, and must never touch the product's
// schemas, topics or consumer groups. These assertions are the whole point of
// the experiment — if the two runtimes are not fed the same inputs under the
// same limits, the numbers are not comparable.
//
// RED first: every test below fails until config/resources.yaml,
// compose.yml, contract/ and lua/ exist.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
)

const benchRoot = ".."

// resourceConfig mirrors config/resources.yaml. Typed fields keep the equality
// checks honest: a missing key decodes to a zero value and fails the comparison
// rather than being silently skipped.
type resourceConfig struct {
	Project   string `yaml:"project"`
	Resources struct {
		CPUs      float64 `yaml:"cpus"`
		MemoryMB  int     `yaml:"memory_mb"`
		PidsLimit int     `yaml:"pids_limit"`
	} `yaml:"resources"`
	Network struct {
		RedisAddr  string `yaml:"redis_addr"`
		MySQLAddr  string `yaml:"mysql_addr"`
		MQEndpoint string `yaml:"mq_endpoint"`
	} `yaml:"network"`
	Pools struct {
		RedisPool    int `yaml:"redis_pool"`
		MySQLMaxOpen int `yaml:"mysql_max_open"`
		MySQLMaxIdle int `yaml:"mysql_max_idle"`
	} `yaml:"pools"`
	Timeouts struct {
		ConnectMS int `yaml:"connect_ms"`
		RequestMS int `yaml:"request_ms"`
		StreamMS  int `yaml:"stream_ms"`
	} `yaml:"timeouts"`
	Features struct {
		JWTKeyEnv      string `yaml:"jwt_key_env"`
		LogLevel       string `yaml:"log_level"`
		MetricsEnabled bool   `yaml:"metrics_enabled"`
	} `yaml:"features"`
	Isolation struct {
		SchemaPrefix   string   `yaml:"schema_prefix"`
		RedisPrefix    string   `yaml:"redis_prefix"`
		RocketMQTopics []string `yaml:"rocketmq_topics"`
		RocketMQGroups []string `yaml:"rocketmq_groups"`
	} `yaml:"isolation"`
	Lua string `yaml:"lua"`
}

func readConfig(t *testing.T) resourceConfig {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(benchRoot, "config", "resources.yaml"))
	if err != nil {
		t.Fatalf("read resources.yaml: %v", err)
	}
	var cfg resourceConfig
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse resources.yaml: %v", err)
	}
	return cfg
}

// composeServices parses compose.yml into raw service maps so each assertion
// reads the file exactly as Compose would.
func composeServices(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(benchRoot, "compose.yml"))
	if err != nil {
		t.Fatalf("read compose.yml: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse compose.yml: %v", err)
	}
	services, ok := doc["services"].(map[string]any)
	if !ok {
		t.Fatal("compose.yml has no services map")
	}
	return services
}

func service(t *testing.T, services map[string]any, name string) map[string]any {
	t.Helper()
	svc, ok := services[name].(map[string]any)
	if !ok {
		t.Fatalf("compose.yml missing service %q", name)
	}
	return svc
}

func envMap(t *testing.T, svc map[string]any, name string) map[string]string {
	t.Helper()
	raw, ok := svc["environment"].(map[string]any)
	if !ok {
		t.Fatalf("service %q has no environment map", name)
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[k] = strings.TrimSpace(strings.Trim(strings.TrimSpace(toScalar(v)), `"'`))
	}
	return out
}

func toScalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return ""
	}
}

// canonicalEnv is the single environment both runtimes must receive. Deriving it
// from resources.yaml means a change to one runtime's compose entry cannot drift
// without failing this test.
func canonicalEnv(cfg resourceConfig) map[string]string {
	return map[string]string{
		"REDIS_ADDR":         cfg.Network.RedisAddr,
		"MYSQL_ADDR":         cfg.Network.MySQLAddr,
		"MQ_ENDPOINT":        cfg.Network.MQEndpoint,
		"REDIS_POOL":         strconv.Itoa(cfg.Pools.RedisPool),
		"MYSQL_MAX_OPEN":     strconv.Itoa(cfg.Pools.MySQLMaxOpen),
		"MYSQL_MAX_IDLE":     strconv.Itoa(cfg.Pools.MySQLMaxIdle),
		"CONNECT_TIMEOUT_MS": strconv.Itoa(cfg.Timeouts.ConnectMS),
		"REQUEST_TIMEOUT_MS": strconv.Itoa(cfg.Timeouts.RequestMS),
		"STREAM_TIMEOUT_MS":  strconv.Itoa(cfg.Timeouts.StreamMS),
		"LOG_LEVEL":          cfg.Features.LogLevel,
		"METRICS_ENABLED":    toScalar(cfg.Features.MetricsEnabled),
		"LUA_PATH":           "/bench/" + filepath.Base(cfg.Lua),
	}
}

// TestRuntimeResourcesAndFeaturesMatch is the fairness gate: CPU, memory, every
// dependency address, pool size, timeout, log level, metrics switch, the JWT key
// source and the Lua file must be identical for both runtimes.
func TestRuntimeResourcesAndFeaturesMatch(t *testing.T) {
	cfg := readConfig(t)
	services := composeServices(t)

	// A zero value means resources.yaml is missing the key, which would let the
	// comparison below pass vacuously.
	if cfg.Resources.CPUs <= 0 || cfg.Resources.MemoryMB <= 0 || cfg.Resources.PidsLimit <= 0 {
		t.Fatalf("resources.yaml must set cpus/memory_mb/pids_limit: %+v", cfg.Resources)
	}
	if cfg.Network.RedisAddr == "" || cfg.Network.MySQLAddr == "" || cfg.Network.MQEndpoint == "" {
		t.Fatalf("resources.yaml must set all three dependency addresses: %+v", cfg.Network)
	}
	if cfg.Features.JWTKeyEnv == "" || cfg.Features.LogLevel == "" {
		t.Fatalf("resources.yaml must set jwt_key_env and log_level: %+v", cfg.Features)
	}

	goSvc := service(t, services, "go-bench")
	javaSvc := service(t, services, "java-bench")

	// Same CPU and memory limits, expressed the way Compose accepts them.
	for name, svc := range map[string]map[string]any{"go-bench": goSvc, "java-bench": javaSvc} {
		if got := numeric(svc["cpus"]); got != cfg.Resources.CPUs {
			t.Errorf("%s cpus = %v, want %v", name, svc["cpus"], cfg.Resources.CPUs)
		}
		if got := memLimitMB(svc["mem_limit"]); got != cfg.Resources.MemoryMB {
			t.Errorf("%s mem_limit = %v, want %dm", name, svc["mem_limit"], cfg.Resources.MemoryMB)
		}
		if got := numeric(svc["pids_limit"]); got != float64(cfg.Resources.PidsLimit) {
			t.Errorf("%s pids_limit = %v, want %d", name, svc["pids_limit"], cfg.Resources.PidsLimit)
		}
	}

	// Identical environment, derived from the same canonical map.
	want := canonicalEnv(cfg)
	goEnv := envMap(t, goSvc, "go-bench")
	javaEnv := envMap(t, javaSvc, "java-bench")
	for key, value := range want {
		if goEnv[key] != value {
			t.Errorf("go-bench %s = %q, want %q", key, goEnv[key], value)
		}
		if javaEnv[key] != value {
			t.Errorf("java-bench %s = %q, want %q", key, javaEnv[key], value)
		}
	}

	// The JWT key comes from one environment variable for both runtimes, and the
	// secret itself is never committed.
	if goEnv["JWT_KEY"] != javaEnv["JWT_KEY"] {
		t.Errorf("JWT key source differs: go=%q java=%q", goEnv["JWT_KEY"], javaEnv["JWT_KEY"])
	}
	if !strings.Contains(goEnv["JWT_KEY"], cfg.Features.JWTKeyEnv) {
		t.Errorf("go-bench JWT_KEY = %q, want a reference to %s", goEnv["JWT_KEY"], cfg.Features.JWTKeyEnv)
	}
	if !strings.Contains(goEnv["JWT_KEY"], "${") {
		t.Errorf("go-bench JWT_KEY looks like a literal secret: %q", goEnv["JWT_KEY"])
	}

	// Both runtimes read the same single Lua file, mounted read-only from the one
	// tracked source, and its content matches the hash declared in the config.
	for name, svc := range map[string]map[string]any{"go-bench": goSvc, "java-bench": javaSvc} {
		if !mountsSameLua(svc, cfg.Lua) {
			t.Errorf("%s must mount %s read-only at /bench/%s", name, cfg.Lua, filepath.Base(cfg.Lua))
		}
	}
	luaRaw, err := os.ReadFile(filepath.Join(benchRoot, filepath.FromSlash(cfg.Lua)))
	if err != nil {
		t.Fatalf("read shared Lua %s: %v", cfg.Lua, err)
	}
	sum := sha256.Sum256(luaRaw)
	if got, want := hex.EncodeToString(sum[:]), luaHash(t, cfg); got != want {
		t.Errorf("lua sha256 = %s, want declared %s", got, want)
	}

	// A second copy of reserve.lua would let one adapter drift from the other.
	var copies []string
	err = filepath.Walk(filepath.Join(benchRoot), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && info.Name() == filepath.Base(cfg.Lua) {
			copies = append(copies, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk benchmark tree: %v", err)
	}
	sort.Strings(copies)
	if len(copies) != 1 {
		t.Errorf("expected exactly one %s, found %v", filepath.Base(cfg.Lua), copies)
	}
}

// luaHash reads the declared digest. resources.yaml stores it beside the path so
// the check is a file-content assertion, not a self-referential one.
func luaHash(t *testing.T, cfg resourceConfig) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(benchRoot, "config", "resources.yaml"))
	if err != nil {
		t.Fatalf("read resources.yaml: %v", err)
	}
	var doc struct {
		LuaSHA256 string `yaml:"lua_sha256"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse resources.yaml: %v", err)
	}
	if doc.LuaSHA256 == "" {
		t.Fatal("resources.yaml must declare lua_sha256")
	}
	return doc.LuaSHA256
}

func mountsSameLua(svc map[string]any, lua string) bool {
	raw, ok := svc["volumes"].([]any)
	if !ok {
		return false
	}
	target := "/bench/" + filepath.Base(lua)
	for _, item := range raw {
		entry, ok := item.(string)
		if !ok {
			continue
		}
		parts := strings.Split(entry, ":")
		if len(parts) != 3 {
			continue
		}
		src := strings.TrimPrefix(parts[0], "./")
		if filepath.ToSlash(src) == lua && parts[1] == target && strings.HasPrefix(parts[2], "ro") {
			return true
		}
	}
	return false
}

func numeric(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case uint64:
		return float64(x)
	default:
		return -1
	}
}

func memLimitMB(v any) int {
	s, ok := v.(string)
	if !ok {
		return -1
	}
	s = strings.TrimSpace(strings.ToLower(s))
	if !strings.HasSuffix(s, "m") {
		return -1
	}
	n := 0
	for _, c := range strings.TrimSuffix(s, "m") {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// TestRejectsSharedProjectSchemaPrefixOrGroup keeps the benchmark out of the
// product. The plan forbids production entry points, consumer groups and real
// user data, so the isolation values must be disjoint from every product name.
func TestRejectsSharedProjectSchemaPrefixOrGroup(t *testing.T) {
	cfg := readConfig(t)
	services := composeServices(t)

	productProjects := []string{"my-market", "my-market-r4-verify"}
	for _, bad := range productProjects {
		if cfg.Project == bad {
			t.Errorf("benchmark project %q collides with product project", bad)
		}
	}
	if cfg.Project == "" {
		t.Fatal("resources.yaml must set project")
	}
	// compose.yml's own name must be the benchmark project, never a product one.
	raw, err := os.ReadFile(filepath.Join(benchRoot, "compose.yml"))
	if err != nil {
		t.Fatalf("read compose.yml: %v", err)
	}
	var doc struct {
		Name string `yaml:"name"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse compose.yml: %v", err)
	}
	if doc.Name != cfg.Project {
		t.Errorf("compose.yml name = %q, want %q", doc.Name, cfg.Project)
	}
	for _, bad := range productProjects {
		if doc.Name == bad {
			t.Errorf("compose.yml name %q is a product project", bad)
		}
	}

	// Schema and Redis prefixes must not reach into product data.
	if cfg.Isolation.SchemaPrefix == "" || cfg.Isolation.RedisPrefix == "" {
		t.Fatal("resources.yaml must set schema_prefix and redis_prefix")
	}
	if !strings.HasPrefix(cfg.Isolation.SchemaPrefix, "bench_") {
		t.Errorf("schema_prefix %q must start with bench_", cfg.Isolation.SchemaPrefix)
	}
	if !strings.HasPrefix(cfg.Isolation.RedisPrefix, "bench:") {
		t.Errorf("redis_prefix %q must start with bench:", cfg.Isolation.RedisPrefix)
	}
	for _, live := range []string{"market", "ai_gateway"} {
		if strings.Contains(cfg.Isolation.SchemaPrefix, live) {
			t.Errorf("schema_prefix %q contains live schema %q", cfg.Isolation.SchemaPrefix, live)
		}
	}

	// Topics and groups must be disjoint from every product name, by exact match
	// and by prefix, in both directions.
	productTopics := []string{
		"seckill.orders", "billing.events", "billing.events.dlq",
		"mall_seckill_orders_v2", "mall_order_work_v1", "mall_order_deadlines_v1",
		"mall_order_events_v1", "mall_promotion_deadlines_v1",
	}
	productGroups := []string{
		"seckill-persist", "mall_seckill_persist_v2",
		"mall_order_worker_v1", "mall_promotion_worker_v1",
	}
	if len(cfg.Isolation.RocketMQTopics) == 0 || len(cfg.Isolation.RocketMQGroups) == 0 {
		t.Fatal("resources.yaml must declare rocketmq_topics and rocketmq_groups")
	}
	for _, topic := range cfg.Isolation.RocketMQTopics {
		if !strings.HasPrefix(topic, "bench_") {
			t.Errorf("topic %q must start with bench_", topic)
		}
		for _, live := range productTopics {
			if overlaps(topic, live) {
				t.Errorf("topic %q overlaps product topic %q", topic, live)
			}
		}
	}
	for _, group := range cfg.Isolation.RocketMQGroups {
		if !strings.HasPrefix(group, "bench_") {
			t.Errorf("group %q must start with bench_", group)
		}
		for _, live := range productGroups {
			if overlaps(group, live) {
				t.Errorf("group %q overlaps product group %q", group, live)
			}
		}
	}

	// The two runtimes must also share these isolation values, or one would
	// consume the other's messages.
	goEnv := envMap(t, service(t, services, "go-bench"), "go-bench")
	javaEnv := envMap(t, service(t, services, "java-bench"), "java-bench")
	for _, key := range []string{"BENCH_PROJECT", "BENCH_SCHEMA_PREFIX", "BENCH_REDIS_PREFIX"} {
		if goEnv[key] != javaEnv[key] {
			t.Errorf("%s differs between runtimes: go=%q java=%q", key, goEnv[key], javaEnv[key])
		}
	}
	if goEnv["BENCH_PROJECT"] != cfg.Project {
		t.Errorf("go-bench BENCH_PROJECT = %q, want %q", goEnv["BENCH_PROJECT"], cfg.Project)
	}
}

// overlaps reports whether two names are equal or one is a prefix of the other,
// which is how a sloppy topic or group name leaks into another domain.
func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// TestContractDefinesAllFourScenarios pins the four scenarios the plan names and
// the three gRPC services both adapters implement.
func TestContractDefinesAllFourScenarios(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(benchRoot, "contract", "benchmark.proto"))
	if err != nil {
		t.Fatalf("read benchmark.proto: %v", err)
	}
	proto := string(raw)
	for _, service := range []string{"AdmissionService", "OrderQueryService", "StreamService"} {
		if !strings.Contains(proto, "service "+service) {
			t.Errorf("benchmark.proto missing service %s", service)
		}
	}
	for _, rpc := range []string{"rpc Reserve(", "rpc GetOrder(", "rpc Stream("} {
		if !strings.Contains(proto, rpc) {
			t.Errorf("benchmark.proto missing %s", rpc)
		}
	}

	raw, err = os.ReadFile(filepath.Join(benchRoot, "contract", "scenarios.yaml"))
	if err != nil {
		t.Fatalf("read scenarios.yaml: %v", err)
	}
	var doc struct {
		Scenarios []struct {
			Name             string   `yaml:"name"`
			Correctness      []string `yaml:"correctness"`
			ThroughputMetric string   `yaml:"throughput_metric"`
		} `yaml:"scenarios"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse scenarios.yaml: %v", err)
	}
	want := []string{"lua_admission", "order_query", "mq_consume", "stream"}
	got := make([]string, 0, len(doc.Scenarios))
	for _, s := range doc.Scenarios {
		if len(s.Correctness) == 0 || s.ThroughputMetric == "" {
			t.Errorf("scenario %q must define correctness preconditions and a throughput metric", s.Name)
		}
		got = append(got, s.Name)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("scenarios = %v, want %v", got, want)
	}
}
