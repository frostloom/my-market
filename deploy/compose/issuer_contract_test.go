// 服务端登录的 issuer 契约。
//
// 一个 compose 栈里只有一个 Keycloak，它按 KC_HOSTNAME 签发 token，token 的
// `iss` 就是这个值。服务验签用的 issuer 必须等于它签发的 issuer，否则每个
// token 都被拒绝。`MARKET_OIDC_ISSUER` 和 `KC_HOSTNAME` 是同一条事实的两个
// 写法。
//
// Browser clients are intentionally absent while the frontend design is being
// rebuilt; the API issuer contract still has to hold for current clients.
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

// Fails if services verify a different issuer than the stack's Keycloak signs.
func TestTheServiceIssuerMatchesTheStackKeycloakHostname(t *testing.T) {
	body := compose(t)
	hostname := regexp.MustCompile(`KC_HOSTNAME:\s*\$\{KC_HOSTNAME:-([^}]+)\}`).FindStringSubmatch(body)
	services := regexp.MustCompile(`MARKET_OIDC_ISSUER:\s*\$\{MARKET_OIDC_ISSUER:-([^}]+)\}`).FindStringSubmatch(body)
	if hostname == nil || services == nil {
		t.Fatal("KC_HOSTNAME or MARKET_OIDC_ISSUER default missing")
	}
	want := hostname[1] + "/realms/my-market"
	if services[1] != want {
		t.Errorf("Keycloak signs %s but services verify %s", want, services[1])
	}
}
