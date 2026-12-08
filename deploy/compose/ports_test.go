// compose 端口不变量（Plan 4 Task 5）。
//
// `rocketmq` profile 声称与冻结的 R4 私有验证栈隔离：自己的镜像 tag、集群名、
// 数据卷、project。但它的 proxy 端口写的是 28081，而这正是
// `my-market-r4-verify` 的 proxy 映射到的宿主端口——两套栈不能同时运行，
// `docker compose --profile rocketmq up` 直接以 "port is already allocated" 失败。
//
// 这个断言把"隔离"从注释变成可检查的事实：开发栈发布的宿主端口不得与私有
// 验证栈的端口集合相交。
package compose_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// privatePorts are the host ports the frozen R4 verification stack publishes.
// They come from deploy/compose/docker-compose.rocketmq-verify.yml and the
// private compose's loopback mappings; they are not ours to take.
var privatePorts = map[string]bool{
	"23307": true, // private MySQL
	"26381": true, // private Redis
	"28081": true, // private RocketMQ proxy
	"28080": true, // private RocketMQ proxy remoting
	"28090": true, // private RocketMQ proxy admin
	"39092": true, // private Kafka
}

func TestDevComposeAvoidsThePrivateStackPorts(t *testing.T) {
	raw, err := os.ReadFile("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	// Only host-side ports matter: "HOST:CONTAINER". A bare "8081" publishes a
	// random host port and cannot collide.
	hostPort := regexp.MustCompile(`(?m)^\s*-\s*"?(\d{2,5}):\d{2,5}"?\s*$`)
	for _, match := range hostPort.FindAllStringSubmatch(string(raw), -1) {
		host := match[1]
		if privatePorts[host] {
			t.Errorf("the dev compose publishes host port %s, which the private R4 stack already holds", host)
		}
	}
	if strings.Contains(string(raw), "28081:8081") {
		t.Error("the dev rocketmq proxy still claims the private stack's 28081")
	}
}
