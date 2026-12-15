// 授权脚本的 SQL 生成契约（Plan 4 Task 8）。
//
// commerce-grant.sh 在双引号字符串里写 ``\\`${MYSQL_DATABASE}\\` ``：shell 把
// `\\` 解析成一个反斜杠，紧跟的反引号就变成**命令替换**的起点。结果是
// `` `commerce` `` 被当作命令执行，脚本报 "commerce: command not found"，
// 权限一条都没授予——而 compose 的 run 仍然"成功"到能继续下一步。
//
// 这个测试用假的 mysql 记录脚本真正会执行的每条 SQL，断言表名出现在
// GRANT 语句里，而不是被 shell 吃掉。
package compose_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGrantScriptPassesTableNamesToMySQL(t *testing.T) {
	root := filepath.Join("..", "..")
	script := "commerce-grant.sh"
	if _, err := os.Stat(script); err != nil {
		t.Fatalf("grant script missing: %v", err)
	}

	// A stand-in for the mysql client: it records each -e argument and exits 0.
	dir := t.TempDir()
	log := filepath.Join(dir, "sql.log")
	fake := filepath.Join(dir, "mysql")
	body := "#!/bin/sh\n" +
		"for arg in \"$@\"; do\n" +
		"  case \"$arg\" in -e) next=1 ;; *) if [ \"${next:-}\" = 1 ]; then printf '%s\\n' \"$arg\" >> '" + log + "'; next=0; fi ;; esac\n" +
		"done\n" +
		"exit 0\n"
	if err := os.WriteFile(fake, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", script)
	cmd.Dir = "."
	cmd.Env = append(os.Environ(),
		"PATH="+dir+":"+os.Getenv("PATH"),
		"MYSQL_HOST=unused", "MYSQL_PORT=3306", "MYSQL_USER=root", "MYSQL_PASSWORD=",
		"MYSQL_DATABASE=commerce",
		"MIGRATION_DIRS=core="+filepath.Join(root, "services/commerce/commerce-core/src/main/resources/db/migration")+
			":trade="+filepath.Join(root, "services/commerce/trade-service/src/main/resources/db/migration"),
		"READ_ONLY_GRANTS=commerce=merchant_order,checkout",
		"WRITE_GRANTS=trade=analytics_outbox",
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("grant script failed: %v\n%s", err, output)
	}
	if strings.Contains(string(output), "command not found") {
		t.Fatalf("the script executed a table name as a command:\n%s", output)
	}

	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("no SQL reached the mysql client: %v", err)
	}
	sql := string(raw)
	for _, table := range []string{"order_line", "checkout", "coupon_instance", "analytics_outbox"} {
		want := "ON `commerce`.`" + table + "` TO"
		if !strings.Contains(sql, want) {
			t.Errorf("no GRANT for %s reached mysql; recorded SQL:\n%s", table, sql)
		}
	}
}
