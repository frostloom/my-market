// 备份恢复演练记录的结构测试（Plan 4 Task 9）。
//
// 演练记录的价值在于它不夸大：已经做过的写"已执行"，没做过的写"未执行"并
// 说明原因。这个测试断言记录同时包含两类，且给出 RPO/RTO——一份只列成功项的
// 记录会让单节点部署看起来像 HA。
package chaos_test

import (
	"os"
	"strings"
	"testing"
)

func TestRestoreDrillSeparatesExecutedFromUntested(t *testing.T) {
	raw, err := os.ReadFile("../../ops/observability/backup/restore-drill.md")
	if err != nil {
		t.Fatalf("read drill record: %v", err)
	}
	body := strings.ToLower(string(raw))
	for _, section := range []string{"## 已执行", "## 未执行", "rpo", "rto"} {
		if !strings.Contains(body, strings.ToLower(section)) {
			t.Errorf("the drill record lacks %q", section)
		}
	}
	if strings.Contains(body, "高可用已验证") {
		t.Error("the record claims verified HA on a single-node stack")
	}
}
