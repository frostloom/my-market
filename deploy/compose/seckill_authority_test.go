// 秒杀权威互斥（Plan 4 Task 11 的切流前提）。
//
// 一条 reservation 只能由一个权威建单。Go 的 consumer（SECKILL_MANAGED_TASKS=on）
// 在 `market` 库里写 `seckill_orders`；Java trade-service 的 consumer
// （ROCKETMQ_SECKILL_CONSUMER_ENABLED=true）在 `commerce` 库里写
// `seckill_reservation`。两者同时开启，同一张券就有两条订单事实、两个库存
// 计数器，而它们各自的对账看不到对方——这正是切换要消除的双写，只是换成
// 跨语言版本。
//
// 这个文件把两件事变成可检查的事实：
//  1. 开发栈里两个消费者默认都关（Go 侧此前根本没有这两个键，等于隐式 off）；
//  2. Go consumer 的 ORDER_ADDR 仍指向真正回答它的 mall-order gRPC 服务——
//     trade-service 只有 HTTP，没有 gRPC OrderService。
package compose_test

import (
	"os"
	"strings"
	"testing"
)

func readCompose(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Fails if the Go consumer's managed path is on by default.
//
// Off is the only safe default: the flag makes the consumer write orders, and
// the Java consumer's flag makes Trade write the same reservations. Two
// authorities both report healthy, because each only checks its own schema.
func TestGoManagedTasksDefaultOff(t *testing.T) {
	consumer := section(t, readCompose(t), "mall-seckill-consumer")
	if !strings.Contains(consumer, "SECKILL_MANAGED_TASKS: ${SECKILL_MANAGED_TASKS:-off}") {
		t.Error("mall-seckill-consumer must declare SECKILL_MANAGED_TASKS defaulting to off;" +
			" leaving the key out hides the switch from the manifest entirely")
	}
}

// Fails if the Java seckill consumer is on by default.
func TestJavaSeckillConsumerDefaultOff(t *testing.T) {
	trade := section(t, readCompose(t), "trade-service")
	if !strings.Contains(trade, "ROCKETMQ_SECKILL_CONSUMER_ENABLED: ${ROCKETMQ_SECKILL_CONSUMER_ENABLED:-false}") {
		t.Error("trade-service must declare ROCKETMQ_SECKILL_CONSUMER_ENABLED defaulting to false")
	}
}

// Fails if the Go consumer's order authority points at a service that does not
// answer it.
//
// The consumer calls the gRPC OrderService for every create, timeout and state
// read. Java's trade-service exposes HTTP only — there is no gRPC server in it —
// so pointing ORDER_ADDR at it makes the consumer fail its startup health check
// ("order authority not serving") and the whole seckill path stops. The switch
// to Java authority needs a Java gRPC OrderService first; until then the
// authority stays with mall-order, which is what this asserts.
func TestGoSeckillConsumerKeepsTheAuthorityThatAnswersIt(t *testing.T) {
	consumer := section(t, readCompose(t), "mall-seckill-consumer")
	if !strings.Contains(consumer, "ORDER_ADDR: mall-order:9112") {
		t.Error("mall-seckill-consumer's ORDER_ADDR must stay mall-order:9112;" +
			" trade-service has no gRPC OrderService to answer it")
	}
}
