// 同源入口的 /v1 前缀归属。
//
// 页面与 API 同源之后，nginx 要替浏览器把 /v1 分给两个不同的服务：
//
//	/v1/metrics/...   Go query-api（分析指标，只读）
//	/v1/chat/completions、/v1/messages、/v1/responses、/v1/models
//	                  AI gateway（模型调用，API Key 计费）
//
// 模板最初把整个 /v1/ 都转给 query-api。今天没有前端调 AI 接口，所以没暴露，
// 但只要有人从页面里发一次模型调用，就会拿到 query-api 的 404——而所有构建、
// 单测、冒烟都是绿的。
//
// 这里从两个服务的路由源码推出归属，再检验模板：AI gateway 声明过的路径必须
// 不落到 query-api，query-api 的路径必须不被 AI 规则截走。
package compose_test

import (
	"regexp"
	"strings"
	"testing"
)

// aiGatewayRoutes returns the paths the gateway registers under /v1.
func aiGatewayRoutes(t *testing.T) []string {
	t.Helper()
	source := readFile(t, "../../services/gateway/cmd/gateway/main.go")
	pattern := regexp.MustCompile(`v1\.(?:POST|GET)\("([^"]+)"`)
	var routes []string
	for _, match := range pattern.FindAllStringSubmatch(source, -1) {
		routes = append(routes, "/v1"+match[1])
	}
	if len(routes) == 0 {
		t.Fatal("no /v1 routes found in the gateway; the check would pass vacuously")
	}
	return routes
}

// v1Locations returns the template's regex locations that could match /v1.
func v1Locations(t *testing.T) []struct {
	expr   string
	target string
} {
	t.Helper()
	template := readFile(t, "../docker/nginx.conf.template")
	blocks := regexp.MustCompile(`(?s)location\s+(~\s+)?(\S+)\s*\{(.*?)\n\s*\}`).FindAllStringSubmatch(template, -1)
	var out []struct {
		expr   string
		target string
	}
	for _, block := range blocks {
		if !strings.Contains(block[2], "v1") {
			continue
		}
		target := ""
		if strings.Contains(block[3], "${QUERY_UPSTREAM}") {
			target = "query"
		} else if strings.Contains(block[3], "${EDGE_UPSTREAM}") {
			target = "edge"
		} else if strings.Contains(block[3], "${TRADE_UPSTREAM}") {
			target = "trade"
		} else if strings.Contains(block[3], "${AI_UPSTREAM}") {
			target = "ai"
		}
		expr := block[2]
		if !strings.HasPrefix(expr, "^") && !strings.HasPrefix(expr, "/") {
			expr = "^" + expr
		}
		out = append(out, struct {
			expr   string
			target string
		}{expr: expr, target: target})
	}
	if len(out) == 0 {
		t.Fatal("no /v1 location in the template; the check would pass vacuously")
	}
	return out
}

// Fails if an AI gateway route is captured by the query-api location.
//
// nginx tries regex locations in file order and takes the first match, so this
// reproduces that: the first matching location decides the upstream.
func TestAIRoutesDoNotFallThroughToTheQueryAPI(t *testing.T) {
	locations := v1Locations(t)
	for _, route := range aiGatewayRoutes(t) {
		target := ""
		for _, location := range locations {
			re, err := regexp.Compile(location.expr)
			if err != nil {
				continue
			}
			if re.MatchString(route) {
				target = location.target
				break // nginx takes the first match
			}
		}
		if target == "query" {
			t.Errorf("the AI gateway serves %s, but the first matching nginx location sends it to query-api;"+
				" a page that calls a model gets query-api's 404", route)
		}
	}
}

// Fails if the query-api metrics path is captured by an AI rule.
func TestMetricsDoNotGoToTheAIGateway(t *testing.T) {
	locations := v1Locations(t)
	metrics := "/v1/metrics/payment_conversion_rate"
	matched := ""
	for _, location := range locations {
		re, err := regexp.Compile(location.expr)
		if err != nil || !re.MatchString(metrics) {
			continue
		}
		matched = location.target
		break // nginx takes the first match
	}
	if matched != "query" {
		t.Errorf("%s must reach query-api, but the first matching location sends it to %q", metrics, matched)
	}
}
