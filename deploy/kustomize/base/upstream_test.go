// 前端反向代理目标的解析性。
//
// 前端的 nginx 把 /api、/v1 转发给 EDGE_UPSTREAM / TRADE_UPSTREAM /
// QUERY_UPSTREAM / AI_UPSTREAM。这四个名字是集群 DNS 名，必须由同一份渲染结果
// 里的 Service 提供，否则 Pod 起得来、探针是绿的，而每一次业务请求都是 502。
//
// 这类缺口静态看清单看不出来：Deployment 引用一个字符串，Service 在另一个
// 文件里，两者不一致时 `kubectl kustomize` 照样成功。所以这里把渲染结果当
// 整体检查：引用了谁，就必须有谁。
//
// 范围限定在**本仓库构建并部署的服务**。MySQL、Redis、Keycloak、ClickHouse
// 是外部依赖，不由这些清单提供，它们出现在配置里是正常的。
package base_test

import (
	"regexp"
	"strings"
	"testing"
)

// proxiedUpstreams returns the values of the four upstream variables a web
// Deployment sets.
func proxiedUpstreams(t *testing.T, rendered string) map[string]string {
	t.Helper()
	pattern := regexp.MustCompile(`- name: (EDGE|TRADE|QUERY|AI)_UPSTREAM\n\s+value: (\S+)`)
	found := map[string]string{}
	for _, match := range pattern.FindAllStringSubmatch(rendered, -1) {
		found[match[1]] = match[2]
	}
	if len(found) == 0 {
		t.Fatal("no *_UPSTREAM found in the render; the check would pass vacuously")
	}
	return found
}

// serviceNames returns the name of every Service in the rendered output.
func serviceNames(t *testing.T, rendered string) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, document := range documents(t, rendered) {
		if !regexp.MustCompile(`(?m)^kind: Service$`).MatchString(document) {
			continue
		}
		if name := regexp.MustCompile(`(?m)^\s{2}name: (\S+)`).FindStringSubmatch(document); name != nil {
			names[name[1]] = true
		}
	}
	return names
}

// Fails if the web tier proxies to a Service the manifests do not create.
//
// The symptom is a page that loads and then 502s on every API call: the
// container is healthy because /healthz is served by nginx itself.
func TestEveryProxiedUpstreamIsAServiceInTheRender(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	for _, overlay := range []string{"../overlays/dev", "../overlays/canary"} {
		rendered, err := render(t, kubectl, overlay)
		if err != nil {
			t.Fatalf("render %s: %v", overlay, err)
		}
		services := serviceNames(t, rendered)
		for variable, target := range proxiedUpstreams(t, rendered) {
			host, _, ok := cutHostPort(target)
			if !ok {
				t.Errorf("%s: %s=%s is not host:port", overlay, variable, target)
				continue
			}
			if !services[host] {
				t.Errorf("%s: %s points at %s, but no Service named %s is rendered;"+
					" every request through that path answers 502 while the pod stays healthy",
					overlay, variable, target, host)
			}
		}
	}
}

func cutHostPort(target string) (host, port string, ok bool) {
	for i := len(target) - 1; i >= 0; i-- {
		if target[i] == ':' {
			if i == 0 || i == len(target)-1 {
				return "", "", false
			}
			return target[:i], target[i+1:], true
		}
	}
	return "", "", false
}

// Fails if a first-party Deployment has no startupProbe.
//
// docs/architecture/build/kustomize-standard.md lists it as part of the
// minimum: without one, a slow cold start is indistinguishable from a hang and
// liveness restarts the pod before it ever became ready. The three Java
// services declare one; this keeps the rule from applying only to whoever
// remembered.
func TestEveryDeploymentHasAStartupProbe(t *testing.T) {
	for file, body := range manifests(t, ".") {
		for _, document := range deploymentDocuments(body) {
			if !strings.Contains(document, "startupProbe:") {
				t.Errorf("%s: %s has no startupProbe; a cold start would be restarted as if it had hung",
					file, field(document, "name"))
			}
		}
	}
}
