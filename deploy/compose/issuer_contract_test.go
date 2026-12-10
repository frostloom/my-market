// 前端登录的 issuer 契约。
//
// 一个 compose 栈里只有一个 Keycloak，它按 KC_HOSTNAME 签发 token，token 的
// `iss` 就是这个值。于是有两条硬约束，任一条不满足登录都失败：
//
//  1. **服务验签用的 issuer 必须等于它签发的 issuer**，否则每个 token 都被
//     拒绝。`MARKET_OIDC_ISSUER` 和 `KC_HOSTNAME` 是同一条事实的两个写法。
//  2. **浏览器拿到的 issuer 必须也是同一个值**，否则 discovery 返回的
//     authorization_endpoint 指向一个浏览器解析不了的地址——登录页永远打不开。
//
// 第 2 条在 compose 里靠宿主 `/etc/hosts` 里的 `127.0.0.1 keycloak` 满足：
// 容器内用服务名解析，宿主浏览器用同一条 hosts 条目解析。两套栈
// （主 compose 与 deploy/keycloak/compose.yml）的 KC_HOSTNAME 不同，是因为
// 它们是两个独立实例；混用会得到「服务拒 token」或「浏览器打不开登录页」。
package compose_test

import (
	"os"
	"regexp"
	"testing"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Fails if the browser and the services are pointed at different issuers.
//
// They read the same realm from the same Keycloak, so a token's `iss` is one
// string. A frontend told to use a different one either fails discovery or
// completes a login whose token every service then rejects.
func TestTheBrowserAndTheServicesUseTheSameIssuer(t *testing.T) {
	body := compose(t)
	services := regexp.MustCompile(`MARKET_OIDC_ISSUER:\s*\$\{MARKET_OIDC_ISSUER:-([^}]+)\}`).FindStringSubmatch(body)
	browser := regexp.MustCompile(`VITE_OIDC_ISSUER:\s*\$\{WEB_OIDC_ISSUER:-([^}]+)\}`).FindStringSubmatch(body)
	if services == nil {
		t.Fatal("no MARKET_OIDC_ISSUER default found; the services would not verify anything")
	}
	if browser == nil {
		t.Fatal("no WEB_OIDC_ISSUER default found; the frontends would have no issuer")
	}
	if services[1] != browser[1] {
		t.Errorf("services verify issuer %s but the browser is sent to %s;"+
			" one of them is a Keycloak this stack does not run", services[1], browser[1])
	}
}

// Fails if the frontends are pointed at an issuer the stack's Keycloak does
// not advertise.
//
// The realm's discovery document reports `issuer` exactly as KC_HOSTNAME
// writes it. Anything else is a second, different Keycloak.
func TestTheWebIssuerMatchesTheStackKeycloakHostname(t *testing.T) {
	body := compose(t)
	hostname := regexp.MustCompile(`KC_HOSTNAME:\s*\$\{KC_HOSTNAME:-([^}]+)\}`).FindStringSubmatch(body)
	browser := regexp.MustCompile(`VITE_OIDC_ISSUER:\s*\$\{WEB_OIDC_ISSUER:-([^}]+)\}`).FindStringSubmatch(body)
	if hostname == nil || browser == nil {
		t.Fatal("KC_HOSTNAME or WEB_OIDC_ISSUER default missing")
	}
	want := hostname[1] + "/realms/my-market"
	if browser[1] != want {
		t.Errorf("the stack's Keycloak issues tokens for %s, but the frontends are configured with %s;"+
			" the login form's action URL would name a host the browser cannot resolve", want, browser[1])
	}
}

// Fails if the web entrypoint's fallback upstream port disagrees with the
// service's own default.
//
// compose and kustomize both set QUERY_UPSTREAM explicitly, so a wrong fallback
// only bites a deployment that leaves it unset — which is exactly the case the
// fallback exists for.
func TestTheWebEntrypointFallsBackToTheRealQueryPort(t *testing.T) {
	entrypoint := readFile(t, "../docker/web-entrypoint.sh")
	fallback := regexp.MustCompile(`QUERY_UPSTREAM="\$\{QUERY_UPSTREAM:-query-api:(\d+)\}"`).FindStringSubmatch(entrypoint)
	if fallback == nil {
		t.Fatal("web-entrypoint.sh has no QUERY_UPSTREAM fallback; an unset variable would render an empty upstream")
	}
	main := readFile(t, "../../services/analytics/query-api/cmd/query-api/main.go")
	listen := regexp.MustCompile(`QUERY_API_ADDR",\s*":(\d+)"`).FindStringSubmatch(main)
	if listen == nil {
		t.Fatal("query-api's default listen address not found")
	}
	if fallback[1] != listen[1] {
		t.Errorf("the entrypoint falls back to query-api:%s but query-api listens on :%s;"+
			" every /v1 request would go to a closed port", fallback[1], listen[1])
	}
}
