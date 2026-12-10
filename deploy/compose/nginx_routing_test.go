// 前端反向代理的路由契约。
//
// 页面与 API 同源，所以 nginx 必须知道 `/api/<前缀>` 归哪个服务：Java 服务没有
// CORS，浏览器不能直连另一个端口。这条表如果只写在 nginx 模板里，就会随着
// 控制器一起漂移——新加一个 `@RequestMapping("/api/catalog/products")`，模板
// 不知道，请求落到 edge，edge 回 404，而所有构建和单测都是绿的。
//
// 这里从控制器源码推出真实的路由表，再拿它检验模板：
//   - trade-service 拥有的每一个路径，必须被转发到 trade；
//   - edge 拥有的每一个路径，必须不被转发到 trade。
package compose_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// route is one URL a controller serves, with path variables replaced.
type route struct {
	path    string // e.g. /api/cart/lines/x
	service string // "trade" or "edge"
}

var (
	classMapping  = regexp.MustCompile(`@RequestMapping\("([^"]*)"\)`)
	methodMapping = regexp.MustCompile(`@(?:Get|Post|Put|Patch|Delete)Mapping(?:\("([^"]*)"\))?`)
	pathVariable  = regexp.MustCompile(`\{[^}]*\}`)
)

// controllerRoutes parses the main sources of both services.
func controllerRoutes(t *testing.T) []route {
	t.Helper()
	var routes []route
	for service, root := range map[string]string{
		"trade": "../../services/commerce/trade-service/src/main/java",
		"edge":  "../../services/commerce/edge/src/main/java",
	} {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, ".java") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			source := string(raw)
			class := classMapping.FindStringSubmatch(source)
			if class == nil {
				return nil
			}
			for _, method := range methodMapping.FindAllStringSubmatch(source, -1) {
				full := class[1] + method[1]
				full = pathVariable.ReplaceAllString(full, "x")
				full = strings.TrimSuffix(full, "/")
				if full != "" {
					routes = append(routes, route{path: full, service: service})
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	if len(routes) == 0 {
		t.Fatal("no controller routes found; the parse changed shape and the check would pass vacuously")
	}
	return routes
}

// tradeRegexes returns the compiled `location ~` expressions from the template.
func tradeRegexes(t *testing.T) []*regexp.Regexp {
	t.Helper()
	raw, err := os.ReadFile("../docker/nginx.conf.template")
	if err != nil {
		t.Fatal(err)
	}
	location := regexp.MustCompile(`(?m)^\s*location\s+~\s+(\S+)\s*\{`)
	var compiled []*regexp.Regexp
	for _, match := range location.FindAllStringSubmatch(string(raw), -1) {
		re, err := regexp.Compile(match[1])
		if err != nil {
			t.Fatalf("nginx location %s is not a regex Go can compile: %v", match[1], err)
		}
		compiled = append(compiled, re)
	}
	if len(compiled) == 0 {
		t.Fatal("no regex locations in nginx.conf.template; the check would pass vacuously")
	}
	return compiled
}

// routedToTrade reports whether the first matching regex location sends the
// path to the trade upstream. nginx tries regex locations in order and takes
// the first match, which is what this reproduces.
func routedToTrade(t *testing.T, regexes []*regexp.Regexp, path string) bool {
	t.Helper()
	raw, err := os.ReadFile("../docker/nginx.conf.template")
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile(`(?s)location\s+~\s+(\S+)\s*\{(.*?)\n\s*\}`).FindAllStringSubmatch(string(raw), -1)
	for _, block := range blocks {
		re, err := regexp.Compile(block[1])
		if err != nil {
			continue
		}
		if re.MatchString(path) {
			return strings.Contains(block[2], "${TRADE_UPSTREAM}")
		}
	}
	return false
}

// Fails if a trade-service route falls through to the edge.
//
// The symptom: the page loads, the request 404s from a service that has never
// heard of the path, and nothing in the build or the unit tests notices.
func TestTradeRoutesAreProxiedToTrade(t *testing.T) {
	regexes := tradeRegexes(t)
	seen := 0
	for _, route := range controllerRoutes(t) {
		if route.service != "trade" {
			continue
		}
		seen++
		if !routedToTrade(t, regexes, route.path) {
			t.Errorf("trade-service serves %s, but nginx sends it to the edge upstream;"+
				" the page gets the edge's 404 for a route that exists", route.path)
		}
	}
	if seen == 0 {
		t.Fatal("no trade routes found; the parse changed shape")
	}
}

// Fails if an edge route is captured by the trade regexes.
//
// The other direction is just as broken: the edge owns the catalog and the
// merchant console, and routing those to trade answers 404 from a service that
// does not implement them.
func TestEdgeRoutesAreNotProxiedToTrade(t *testing.T) {
	regexes := tradeRegexes(t)
	seen := 0
	for _, route := range controllerRoutes(t) {
		if route.service != "edge" {
			continue
		}
		seen++
		if routedToTrade(t, regexes, route.path) {
			t.Errorf("the edge serves %s, but nginx sends it to the trade upstream", route.path)
		}
	}
	if seen == 0 {
		t.Fatal("no edge routes found; the parse changed shape")
	}
}
