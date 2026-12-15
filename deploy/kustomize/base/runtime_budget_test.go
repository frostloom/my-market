package base_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestJavaImageHeapLeavesNativeHeadroom pins the container memory budget.
//
// The Java deployments run with a 512Mi limit, and trade-service runs with
// 768Mi. MaxRAMPercentage=75 sized the heap at 384Mi inside a 512Mi limit,
// leaving too little for metaspace, thread stacks, direct buffers and the
// RocketMQ client; a checkout burst OOMKilled every trade replica even after
// the heap dropped to 50%. The heap percentage must leave at least half the
// limit for native memory.
func TestJavaImageHeapLeavesNativeHeadroom(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docker", "java-service.Dockerfile"))
	if err != nil {
		t.Fatalf("read Java Dockerfile: %v", err)
	}
	match := regexp.MustCompile(`-XX:MaxRAMPercentage=(\d+)`).FindSubmatch(raw)
	if match == nil {
		t.Fatal("Java Dockerfile has no MaxRAMPercentage setting")
	}
	percentage, err := strconv.Atoi(string(match[1]))
	if err != nil {
		t.Fatalf("parse MaxRAMPercentage: %v", err)
	}
	if percentage > 50 {
		t.Fatalf("MaxRAMPercentage=%d leaves less than half of the 512Mi limit for native memory", percentage)
	}
}

// TestTradeRocketMqLogDirectoryIsWritable fails if a trade workload with a
// read-only root filesystem has no writable RocketMQ log directory. The 5.x
// client writes ${user.home}/logs/rocketmq while building its producer; an
// unwritable path makes every outbox retry rebuild the client and fail.
func TestTradeRocketMqLogDirectoryIsWritable(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	for _, overlay := range []string{"../overlays/dev", "../overlays/canary", "../overlays/kind"} {
		rendered, err := render(t, kubectl, overlay)
		if err != nil {
			t.Fatalf("%s does not render: %v", overlay, err)
		}
		checked := 0
		for _, document := range documents(t, rendered) {
			if !topLevelKind(document, "Deployment") {
				continue
			}
			name := field(document, "name")
			if name != "trade-service" && name != "trade-service-canary" {
				continue
			}
			checked++
			if !strings.Contains(document, "readOnlyRootFilesystem: true") {
				continue
			}
			if !hasWritableMount(document, "/home/app/logs") {
				t.Errorf("%s: %s has no writable /home/app/logs; RocketMQ client initialization fails", overlay, name)
			}
		}
		if checked == 0 {
			t.Fatalf("%s rendered no trade Deployment", overlay)
		}
	}
}
