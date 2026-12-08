// 迁移 Job 的入口契约（Plan 4 Task 8）。
//
// Spring Boot 的可执行 jar 把业务类放在 BOOT-INF/classes 下，普通
// `java -cp app.jar SomeMain` 永远找不到类——Job 以 ClassNotFoundException
// 失败，或者更糟：如果它被改成"找不到类就跳过"，迁移就静默不执行。
// 唯一能跑 BOOT-INF 下类的入口是 Spring Boot 的 launcher：
//
//	java -cp /app/app.jar -Dloader.main=<class> org.springframework.boot.loader.launch.PropertiesLauncher
//
// 这个断言渲染后的 Job 用的正是这个形式。
package base_test

import (
	"os/exec"
	"strings"
	"testing"
)

func TestMigrationJobUsesTheSpringBootLauncher(t *testing.T) {
	kubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	output, err := exec.Command(kubectl, "kustomize", "../overlays/dev").Output()
	if err != nil {
		t.Fatalf("kubectl kustomize: %v", err)
	}
	rendered := string(output)

	// The Job document is the one whose pod template names the migration class.
	index := strings.Index(rendered, "loader.main=com.frostloom.market.edge.CommerceMigration")
	if index < 0 {
		t.Fatal("no Job names loader.main=com.frostloom.market.edge.CommerceMigration; " +
			"a plain `java -cp app.jar <class>` cannot see classes under BOOT-INF/classes")
	}
	if !strings.Contains(rendered, "org.springframework.boot.loader.launch.PropertiesLauncher") {
		t.Error("the migration Job does not use the Spring Boot launcher")
	}
}
