// /config.js 的两个白名单必须一致。
//
// 部署配置到达页面要过两道门：
//
//  1. 容器的入口脚本 web-entrypoint.sh 只把 CONFIG_KEYS 里的环境变量写进
//     /config.js；
//  2. 页面 runtime-config.ts 只读取自己的 CONFIG_KEYS。
//
// 两份清单分别维护。多写一个变量进 compose、却没进入口脚本的白名单，页面读到的
// 就是空——"配置了但不生效"，而且没有任何报错；反过来，入口脚本多写一个、页面
// 不读，只是往公开文件里多放一个值。前者是本测试存在的理由。
package compose_test

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// shellConfigKeys returns the CONFIG_KEYS the entrypoint writes.
func shellConfigKeys(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../docker/web-entrypoint.sh")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^CONFIG_KEYS="([^"]*)"`).FindStringSubmatch(string(raw))
	if match == nil {
		t.Fatal("web-entrypoint.sh declares no CONFIG_KEYS; /config.js would carry nothing")
	}
	return strings.Fields(match[1])
}

// pageConfigKeys returns the keys runtime-config.ts reads from the global.
func pageConfigKeys(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../../packages/web/src/runtime-config.ts")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)const CONFIG_KEYS = \[(.*?)\] as const`).FindStringSubmatch(string(raw))
	if block == nil {
		t.Fatal("runtime-config.ts declares no CONFIG_KEYS array")
	}
	var keys []string
	for _, match := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(block[1], -1) {
		keys = append(keys, match[1])
	}
	return keys
}

// Fails if a key the page reads is never written, or the entrypoint writes a
// key the page throws away.
//
// The symptom of the first is a deployment variable that is set, present in the
// container, and invisible to the page: the feature it configures simply does
// not turn on.
func TestTheEntrypointAndThePageAgreeOnConfigKeys(t *testing.T) {
	written := shellConfigKeys(t)
	read := pageConfigKeys(t)

	writtenSet := map[string]bool{}
	for _, key := range written {
		writtenSet[key] = true
	}
	readSet := map[string]bool{}
	for _, key := range read {
		readSet[key] = true
	}

	for _, key := range read {
		if !writtenSet[key] {
			t.Errorf("the page reads %s but web-entrypoint.sh never writes it; a deployment that sets it changes nothing",
				key)
		}
	}
	for _, key := range written {
		if !readSet[key] {
			t.Errorf("web-entrypoint.sh writes %s but the page drops it; the value is published in a public file for nothing",
				key)
		}
	}

	// Two identical lists would also satisfy the loops above only if both were
	// empty; make the vacuous case explicit.
	if len(read) == 0 {
		t.Fatal("the page reads no configuration key at all")
	}
	sortedWritten, sortedRead := append([]string(nil), written...), append([]string(nil), read...)
	sort.Strings(sortedWritten)
	sort.Strings(sortedRead)
	if strings.Join(sortedWritten, ",") != strings.Join(sortedRead, ",") {
		t.Logf("entrypoint: %v\npage:       %v", sortedWritten, sortedRead)
	}
}
