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
// 让它们失败的改动：把 initdb 挂载改回目录；或从 init 脚本里去掉 `$$` 转义。
package compose_test

import (
	"os"
	"strings"
	"testing"
)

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
