// 普通商城入口切换的 compose 契约（Plan 3 Task 12）。
//
// 这两个断言都来自一个真实的缺陷：`mall-bff` 读 `COMMERCE_ENTRY`，但 compose
// 只把它传给了 `mall-order-worker`——而 worker 根本不读这个变量。于是
// `COMMERCE_ENTRY=java` 只改变了一个没人看的服务：BFF 继续用 Go 提供商品/
// 购物车/订单，Java trade-service 同时也在提供同一组路径，正是切换要消除的
// 双写。清单看起来是对的，只有实际启动后才看得出。
package compose_test

import (
	"os"
	"strings"
	"testing"
)

// Fails if the service that reads COMMERCE_ENTRY is not given it.
//
// The reader is `mall-bff` (services/mall-bff/main.go); the worker is not. A
// value that reaches only a service that ignores it is the exact shape of the
// defect this test exists for.
func TestCommerceEntryReachesTheServiceThatReadsIt(t *testing.T) {
	raw, err := os.ReadFile("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	bff := section(t, string(raw), "mall-bff")
	if !strings.Contains(bff, "COMMERCE_ENTRY:") {
		t.Error("mall-bff does not receive COMMERCE_ENTRY; the entry switch would change nothing it serves")
	}
}

// Fails if a fresh Compose stack silently rolls back to the retired entry.
//
// The switch is a deployment decision with two implementations behind it. A
// default of `go` would make ordinary commerce write through the legacy path
// on every environment that does not set the value. Java is the verified
// authority; Go is the explicit rollback.
func TestCommerceEntryDefaultsToTheJavaEntry(t *testing.T) {
	raw, err := os.ReadFile("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	bff := section(t, string(raw), "mall-bff")
	if !strings.Contains(bff, "COMMERCE_ENTRY: ${COMMERCE_ENTRY:-java}") {
		t.Error("mall-bff must default COMMERCE_ENTRY to java; Go is explicit rollback only")
	}
}
