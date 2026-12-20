// 分析栈 compose 的启动契约（Plan 4 Task 3）。
//
// 这两个断言都来自一次真实的启动失败，不是风格偏好：
//
//  1. ClickHouse 官方镜像的 /entrypoint.sh 只处理 initdb 目录下的**文件**
//     （*.sh / *.sql / *.sql.gz / ...），子目录整条被 "ignoring" 跳过。
//     把 migrations 挂成子目录，表就永远不存在，connector 启动即
//     "Connection to ClickHouse is not active"，而容器仍然 healthy。
//
//  2. docker compose 在把 YAML 交给 shell 之前会先做变量替换，所以 init
//     脚本里的 `$f` / `$name` 会先被替成空串，循环一次都不执行、connector
//     一个都不注册，且命令以 0 退出。要保留给 shell 的 `$` 必须写成 `$$`。
//
//  3. cp-kafka-connect 基础镜像自带 `/etc/confluent/docker/healthcheck.sh`，
//     它探测的是 `http://$CONNECT_REST_ADVERTISED_HOST_NAME:$CONNECT_REST_PORT/connectors`。
//     Confluent 的入口脚本只在自己的进程里补默认值 8083，不会把
//     CONNECT_REST_PORT 导出给 healthcheck 那个子 shell；compose 里没写这个
//     变量，探测 URL 就成了 `http://connect:/connectors`（端口为空），curl
//     永远返回 000，容器永远 unhealthy——而 REST 接口本身一直是 200。
//
// 让它们失败的改动：把 initdb 挂载改回目录；从 init 脚本里去掉 `$$` 转义；
// 或删掉 connect 的 CONNECT_REST_PORT。
package compose_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const realmPath = "../../deploy/keycloak/realm/my-market-realm.json"

func compose(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// section returns the YAML block of one service: from its key up to the next
// two-space-indented key. Blank lines and full-line comments belong to no
// service, so they end the block as well.
func section(t *testing.T, body, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, "\n  "+name+":")
	if !ok {
		t.Fatalf("service %q missing", name)
	}
	lines := strings.Split(rest, "\n")
	var kept []string
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		indented := len(line) - len(strings.TrimLeft(line, " "))
		// A comment at the service's own indent introduces the next service;
		// a deeper one documents this one and stays inside the block.
		if strings.HasPrefix(trimmed, "#") && indented <= 2 {
			break
		}
		if trimmed != "" && indented == 2 {
			break
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// TestClickHouseInitMountsFilesNotDirectories guards the mount shape: the
// entrypoint ignores directories, so a healthy container can still have no
// analytics schema at all.
func TestClickHouseInitMountsFilesNotDirectories(t *testing.T) {
	block := section(t, compose(t), "clickhouse")
	var mounts []string
	for _, line := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "- ") || !strings.Contains(trimmed, "/docker-entrypoint-initdb.d") {
			continue
		}
		mounts = append(mounts, trimmed)
	}
	if len(mounts) == 0 {
		t.Fatal("clickhouse has no initdb mount; the analytics schema would never be created")
	}
	for _, mount := range mounts {
		source := strings.SplitN(strings.TrimPrefix(mount, "- "), ":", 2)[0]
		if !strings.HasSuffix(source, ".sql") {
			t.Errorf("initdb mount %q is not a .sql file; ClickHouse's entrypoint ignores directories", mount)
		}
	}
}

// TestConnectHealthcheckCanResolveItsPort guards the healthcheck's port.
//
// The image's healthcheck.sh probes
// `http://$CONNECT_REST_ADVERTISED_HOST_NAME:$CONNECT_REST_PORT/connectors`.
// Confluent's launcher fills CONNECT_REST_PORT with 8083 for its own process but
// does not export it to the healthcheck subshell, so unless compose sets it the
// probe becomes `http://connect:/connectors` — empty port, curl exit 7, status
// 000, and a container that reports unhealthy forever while its REST API answers
// 200. This was observed on a running stack, not inferred: `curl` against
// `http://$CONNECT_REST_ADVERTISED_HOST_NAME:$CONNECT_REST_PORT/connectors`
// inside the container returned 000, and the health log repeated
// "Kafka Connect HTTP state: 000 (waiting for 200)" 1301 times.
func TestConnectHealthcheckCanResolveItsPort(t *testing.T) {
	block := section(t, compose(t), "connect")
	if !strings.Contains(block, "CONNECT_REST_PORT:") {
		t.Fatal("connect does not set CONNECT_REST_PORT; the image healthcheck probes http://$CONNECT_REST_ADVERTISED_HOST_NAME:$CONNECT_REST_PORT/connectors and gets an empty port")
	}
	// The value must be the port the REST server actually listens on. The
	// published mapping is "127.0.0.1:28083:8083", so the container port is
	// whatever follows the last colon — read it from the file rather than
	// hard-coding, so changing the mapping cannot silently desynchronise them.
	var containerPort string
	for _, line := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "- \"") || !strings.Contains(trimmed, ":8083\"") {
			continue
		}
		containerPort = strings.TrimSuffix(strings.TrimPrefix(trimmed, "- \""), "\"")
		containerPort = containerPort[strings.LastIndex(containerPort, ":")+1:]
	}
	if containerPort == "" {
		t.Fatal("connect has no published port ending in :8083; cannot verify CONNECT_REST_PORT")
	}
	want := "CONNECT_REST_PORT: \"" + containerPort + "\""
	if !strings.Contains(block, want) && !strings.Contains(block, "CONNECT_REST_PORT: "+containerPort) {
		t.Errorf("connect must set CONNECT_REST_PORT to the REST port %s", containerPort)
	}
}

// TestConnectorInitUsesOnlyToolsTheInitImageHas guards a dependency the init
// image does not provide. `curlimages/curl` is a minimal Alpine image: it has
// busybox sed but no `envsubst` (that ships with gettext). The script used
// envsubst, so the first time it actually reached that line it died with
// "envsubst: not found" and exit 1 — no connector registered, and the failure
// only shows once the `$$` escaping above is correct enough to get there.
func TestConnectorInitUsesOnlyToolsTheInitImageHas(t *testing.T) {
	block := section(t, compose(t), "analytics-connect-init")
	// Comments name the missing tool on purpose, so they must not count as use.
	var code strings.Builder
	for _, line := range strings.Split(block, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		code.WriteString(line)
		code.WriteString("\n")
	}
	if strings.Contains(code.String(), "envsubst") {
		t.Error("analytics-connect-init calls envsubst, which curlimages/curl does not ship")
	}
	// The replacement values go through sed, whose replacement string treats
	// \ & | specially: an unescaped `&` in a password re-inserts the whole
	// match, registering the connector with the wrong credential.
	if !strings.Contains(block, "escape()") {
		t.Error("analytics-connect-init substitutes without escaping sed metacharacters")
	}
}

// TestKafkaInitKeepsTheTopicLoopVariableForTheShell guards the same `$$`
// escaping in kafka-init. A single `$t` is consumed by compose before bash
// sees it, so the script creates a bogus topic named after the next flag and
// every real topic the connectors expect is missing; the DLQ topic then fails
// connector initialization with a timeout.
func TestKafkaInitKeepsTheTopicLoopVariableForTheShell(t *testing.T) {
	block := section(t, compose(t), "kafka-init")
	if !strings.Contains(block, "--topic $$t ") {
		t.Fatal("kafka-init must pass $$t to kafka-topics.sh so compose does not interpolate the loop variable away")
	}
	for _, topic := range []string{
		"commerce.behavior.v1",
		"commerce.messaging.behavior.v1",
		"commerce.messaging.facts.v1",
		"commerce.trade.facts.v1",
		"commerce.marketing.facts.v1",
		"commerce.review.facts.v1",
		"analytics.facts.dlq",
		"analytics.behavior.dlq",
	} {
		if !strings.Contains(block, topic) {
			t.Errorf("kafka-init does not create topic %s", topic)
		}
	}
}

// TestConnectorInitUpdatesExistingConnectorWithConfigObject guards the
// idempotent update path. POST /connectors takes {name, config}, while
// PUT /connectors/{name}/config takes only the config object; sending the
// wrapper makes every rerun fail with 400 and leaves the running connector on
// its old topics.
func TestConnectorInitUpdatesExistingConnectorWithConfigObject(t *testing.T) {
	block := section(t, compose(t), "analytics-connect-init")
	if strings.Contains(block, `--data-binary "$$body" "http://connect:8083/connectors/$$name/config"`) {
		t.Error("analytics-connect-init sends the {name, config} wrapper to PUT /config")
	}
	for _, want := range []string{
		`config=$$(printf '%s\n' "$$body" | sed 's/^  },$$/  }/' | sed -n`,
		`sed '1s/.*/{/; $$s/.*/}/'`,
		`--data-binary "$$config" "http://connect:8083/connectors/$$name/config"`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("analytics-connect-init does not extract the config object for PUT /config: missing %q", want)
		}
	}
}

// TestConnectorInitExtractsConfigFromConnectorJSON runs the same shell
// pipeline against the committed connector files and against a wrapper with a
// top-level key after "config", proving the PUT body is the config object.
func TestConnectorInitExtractsConfigFromConnectorJSON(t *testing.T) {
	block := section(t, compose(t), "analytics-connect-init")
	const pipeline = `sed 's/^  },$/  }/' | sed -n '/^  "config": {$/,/^  }$/p' | sed '1s/.*/{/; $s/.*/}/'`
	escaped := strings.ReplaceAll(pipeline, "$", "$$")
	if !strings.Contains(block, escaped) {
		t.Fatalf("analytics-connect-init does not contain the tested config extraction pipeline")
	}
	for _, name := range []string{"clickhouse-sink.json", "clickhouse-behavior-sink.json"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "analytics", "connectors", name))
		if err != nil {
			t.Fatal(err)
		}
		var wrapper struct {
			Config map[string]any `json:"config"`
		}
		if err := json.Unmarshal(raw, &wrapper); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		trimmed := strings.TrimSpace(string(raw))
		if !strings.HasSuffix(trimmed, "  }\n}") {
			t.Fatalf("%s: test expects two-space pretty JSON with config closing at column 2", name)
		}
		withTrailingKey := strings.TrimSuffix(trimmed, "  }\n}") +
			"  },\n  \"extra\": true\n}\n"
		for _, input := range []string{string(raw), withTrailingKey} {
			cmd := exec.Command("sh", "-c", pipeline)
			cmd.Stdin = bytes.NewReader([]byte(input))
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s extraction: %v", name, err)
			}
			var got map[string]any
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("%s extraction produced invalid JSON: %v\n%s", name, err, out)
			}
			if !reflect.DeepEqual(got, wrapper.Config) {
				t.Fatalf("%s extracted config differs from the wrapper's config", name)
			}
		}
	}
}

// TestConnectorInitKeepsShellVariablesForTheShell guards the `$$` escaping.
// A single `$` is consumed by compose, leaving the shell a loop over an empty
// word — no connector registered, exit code 0, and no signal anywhere.
func TestConnectorInitKeepsShellVariablesForTheShell(t *testing.T) {
	block := section(t, compose(t), "analytics-connect-init")
	for _, line := range strings.Split(block, "\n") {
		for _, token := range []string{"$f", "$name", "$body"} {
			index := strings.Index(line, token)
			for index >= 0 {
				if index == 0 || line[index-1] != '$' {
					t.Errorf("unescaped %s in the connector init script (compose interpolates it away): %s",
						token, strings.TrimSpace(line))
				}
				next := strings.Index(line[index+1:], token)
				if next < 0 {
					break
				}
				index += 1 + next
			}
		}
	}
}

// TestReconcilerRunsAsAnAIProfileService guards the gateway /admin/health
// dependency: without a reconciler container the health aggregate reports it
// unreachable forever, and its database/token wiring must match billing.
func TestReconcilerRunsAsAnAIProfileService(t *testing.T) {
	block := section(t, compose(t), "reconciler")
	for _, want := range []string{
		"profiles: [ai]",
		"services/billing/cmd/reconciler",
		"RECONCILER_PORT: \"9106\"",
		"BILLING_ADDR: billing:9101",
		"CONTROL_PLANE_TOKEN:",
		"ai_gateway",
		"http://127.0.0.1:9106/healthz",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("reconciler compose service missing %q", want)
		}
	}
	if strings.Contains(compose(t), "reconciler 暂无容器") {
		t.Error("gateway comment still says reconciler has no container")
	}
}
