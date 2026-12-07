// Kafka → ClickHouse Sink 的系统测试入口（Plan 4 Task 3）。
//
// 真正的断言在 tests/test_sink_integration.py：它需要真实的 Kafka、Kafka
// Connect 与 ClickHouse，用真实的 Crash/重投来证明 FINAL 计数不随重放增长。
// 这个 Go 测试只做一件事——把它接到 `go test` 的失败传播上：
//
//   - 环境未配置时 Skip，而不是假装通过（脚本自己的 SKIP 也转成 Skip）；
//   - 脚本任何一项检查失败、或进程非零退出，这里必须 FAIL；
//   - 输出完整打到 t.Log，失败时能直接看到是哪一项检查。
//
// 用一个包装而不是复制断言：两套实现会在某一天给出两个不同的答案。
package connectors_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestSinkIntegrationKeepsTheReportStable 运行真实的 sink 集成脚本。
//
// 会让它失败的改动：把脚本的非零退出吞掉；在环境未配置时不 Skip 而是直接
// 通过；或让脚本的 FAIL 行不再导致失败。
func TestSinkIntegrationKeepsTheReportStable(t *testing.T) {
	required := []string{"KAFKA_BOOTSTRAP", "CONNECT_URL", "CLICKHOUSE_URL", "CLICKHOUSE_USER"}
	for _, name := range required {
		if os.Getenv(name) == "" {
			t.Skipf("%s is unset: the sink semantics need the real Kafka/Connect/ClickHouse stack", name)
		}
	}

	cmd := exec.Command("python3", "-I", "tests/test_sink_integration.py")
	cmd.Dir = "."
	output, err := cmd.CombinedOutput()
	t.Logf("sink integration output:\n%s", output)
	if strings.Contains(string(output), "SKIP:") {
		t.Skip("the script declined to run; a skip is not a pass")
	}
	if err != nil {
		t.Fatalf("sink integration failed: %v", err)
	}
	if strings.Contains(string(output), "FAIL ") {
		t.Fatal("the script reported a failed check while exiting zero")
	}
}
