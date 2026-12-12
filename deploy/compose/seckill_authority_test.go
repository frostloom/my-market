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
//  2. Trade now exposes gRPC, but the Go consumer stays on its current
//     mall-order authority until the cutover is explicitly flipped.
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

// Refund execution requires a real provider adapter. It must stay dark by
// default instead of marking refunds successful without money moving.
func TestSeckillRefundExecutionDefaultOff(t *testing.T) {
	trade := section(t, readCompose(t), "trade-service")
	if !strings.Contains(trade,
		"SECKILL_REFUND_EXECUTION_ENABLED: ${SECKILL_REFUND_EXECUTION_ENABLED:-false}") {
		t.Error("trade-service must declare refund execution defaulting to false")
	}
}

// Fails if the Go consumer's order authority points at a service that does not
// answer it.
//
// The consumer calls the gRPC OrderService for every create, timeout and state
// read. Trade now has that endpoint, but the default compose switch remains on
// mall-order until the explicit cutover and old-channel drain are performed.
func TestGoSeckillConsumerKeepsTheAuthorityThatAnswersIt(t *testing.T) {
	consumer := section(t, readCompose(t), "mall-seckill-consumer")
	if !strings.Contains(consumer, "ORDER_ADDR: ${SECKILL_ORDER_ADDR:-mall-order:9112}") {
		t.Error("mall-seckill-consumer must default to mall-order:9112 and allow an explicit Java gRPC cutover")
	}
}

// Fails if Trade's gRPC server is not given a listener port and the same
// control-plane token the Go authority client sends.
func TestTradeExposesTokenProtectedOrderGrpc(t *testing.T) {
	trade := section(t, readCompose(t), "trade-service")
	if !strings.Contains(trade, `COMMERCE_TRADE_GRPC_PORT: "9091"`) {
		t.Error("trade-service must expose the Java OrderService gRPC port 9091")
	}
	if !strings.Contains(trade,
		"COMMERCE_TRADE_GRPC_CONTROL_TOKEN: ${CONTROL_PLANE_TOKEN:?CONTROL_PLANE_TOKEN is required for Trade gRPC}") {
		t.Error("trade-service gRPC must require the control-plane token")
	}
}

// Fails if the BFF cannot route an S-voucher payment to the same explicitly
// selected Java authority. The consumer switch alone would create an order in
// Java while the browser payment still landed in mall-order.
func TestBffCanRouteManagedPaymentsToJava(t *testing.T) {
	bff := section(t, readCompose(t), "mall-bff")
	if !strings.Contains(bff, "SECKILL_ORDER_ADDR: ${SECKILL_ORDER_ADDR:-}") {
		t.Error("mall-bff must accept the explicit SECKILL_ORDER_ADDR switch; empty keeps legacy")
	}
}
