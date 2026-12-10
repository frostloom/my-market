// 自助注册的部署契约。
//
// 注册由三件事共同决定，三者分别在三个文件里：
//
//  1. realm 的 registrationAllowed —— Keycloak 认不认 kc_action=register；
//  2. 前端容器的 VITE_OIDC_REGISTRATION —— 页面要不要显示"注册新账号"；
//  3. 两者必须同时开或同时关。
//
// 任何一处单独改动都会得到一个坏状态：realm 关着、页面显示链接，买家填完表单
// 才发现自己没有账号；realm 开着、页面不显示，唯一的开户方式又回到管理员控制台。
// 两边都是"看起来能用、实际不能"的失败，且没有任何测试会红。
package compose_test

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// realmRegistrationAllowed reads the realm's registration switch from the
// export, and fails when the field is absent: an absent key is not "off", it is
// a realm whose behaviour depends on Keycloak's default.
func realmRegistrationAllowed(t *testing.T) bool {
	t.Helper()
	raw, err := os.ReadFile(realmPath)
	if err != nil {
		t.Fatal(err)
	}
	var realm map[string]any
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatalf("%s is not valid JSON: %v", realmPath, err)
	}
	value, ok := realm["registrationAllowed"].(bool)
	if !ok {
		t.Fatalf("%s must declare registrationAllowed explicitly", realmPath)
	}
	return value
}

// webServices returns the compose block of each frontend.
func webServices(t *testing.T) map[string]string {
	t.Helper()
	body := compose(t)
	found := map[string]string{}
	for _, name := range []string{"customer-web", "operations-web", "merchant-web"} {
		found[name] = section(t, body, name)
	}
	return found
}

// Fails if a frontend container does not pass VITE_OIDC_REGISTRATION through.
//
// The value is written into /config.js by the entrypoint, which only emits the
// keys on its allowlist. A key missing from the container's environment is a
// gate that never offers registration, however the realm is configured.
func TestEveryFrontendPassesTheRegistrationSwitch(t *testing.T) {
	pattern := regexp.MustCompile(`VITE_OIDC_REGISTRATION:\s*\$\{WEB_OIDC_REGISTRATION:-(\w+)\}`)
	for name, block := range webServices(t) {
		if !pattern.MatchString(block) {
			t.Errorf("%s does not set VITE_OIDC_REGISTRATION from WEB_OIDC_REGISTRATION; "+
				"the page cannot know whether the realm accepts sign-up", name)
		}
	}
}

// Fails if any frontend's default and the realm disagree about registration.
//
// This is the pair that must move together. The default is what a developer
// gets with no .env, so it is the value the checked-in realm has to match.
//
// Every frontend is checked, not just one: the three services each write their
// own line, so flipping one of them to `off` while the realm stays open hides
// sign-up on that app alone — the merchant console losing a way to register
// while the storefront keeps it.
func TestTheComposeRegistrationDefaultMatchesTheRealm(t *testing.T) {
	pattern := regexp.MustCompile(`VITE_OIDC_REGISTRATION:\s*\$\{WEB_OIDC_REGISTRATION:-(\w+)\}`)
	realmOpen := realmRegistrationAllowed(t)

	for name, block := range webServices(t) {
		match := pattern.FindStringSubmatch(block)
		if match == nil {
			t.Errorf("%s sets no registration switch; see TestEveryFrontendPassesTheRegistrationSwitch", name)
			continue
		}
		composeOpen := match[1] == "on"
		if composeOpen != realmOpen {
			t.Errorf("%s defaults registration to %q while the realm has registrationAllowed=%t; "+
				"the gate would %s the link against a realm that %s it",
				name, match[1], realmOpen,
				map[bool]string{true: "offer", false: "hide"}[composeOpen],
				map[bool]string{true: "accepts", false: "refuses"}[realmOpen])
		}
	}
}

// Fails if the realm opens registration without the password policy that makes
// a self-registered account safe to keep.
//
// Until this change every account was created by an administrator, so the realm
// carried no passwordPolicy and nothing forced a new buyer's password to be
// anything. Once anyone can register, the same realm lets them choose "1".
func TestAnOpenRealmStillPoliciesNewPasswords(t *testing.T) {
	if !realmRegistrationAllowed(t) {
		t.Skip("registration is closed; the policy is only load-bearing once anyone can register")
	}
	raw, err := os.ReadFile(realmPath)
	if err != nil {
		t.Fatal(err)
	}
	var realm map[string]any
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatalf("%s is not valid JSON: %v", realmPath, err)
	}
	policy, _ := realm["passwordPolicy"].(string)
	if !strings.Contains(policy, "length") {
		t.Fatalf("registration is open but passwordPolicy is %q; a new buyer may choose a one-character password",
			policy)
	}
}
