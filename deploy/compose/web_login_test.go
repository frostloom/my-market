// 前端登录回调的部署契约。
//
// Keycloak 只把浏览器送回该 client 注册过的 redirect URI。compose 里三个前端
// 各自声明了自己的回调地址（CUSTOMER_WEB_REDIRECT_URI 的默认值），而 realm
// 是单独一份 JSON——两边各写一次，就有第三种状态：镜像起得来、页面打得开，
// 点“登录”却被 Keycloak 以 invalid_redirect_uri 拒绝，且没有任何测试会红。
//
// 这里让 realm 跟着 compose 走：compose 声明的每一个前端回调，都必须在
// realm 的 commerce-edge 客户端里注册。改了端口却忘了改 realm，测试先红。
package compose_test

import (
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

const realmPath = "../keycloak/realm/my-market-realm.json"

// realmClient returns the named client from the realm export, or fails.
func realmClient(t *testing.T, clientID string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(realmPath)
	if err != nil {
		t.Fatal(err)
	}
	var realm struct {
		Clients []map[string]any `json:"clients"`
	}
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatalf("%s is not valid JSON: %v", realmPath, err)
	}
	for _, client := range realm.Clients {
		if client["clientId"] == clientID {
			return client
		}
	}
	t.Fatalf("%s has no client %q", realmPath, clientID)
	return nil
}

// declaredRedirects returns the default value of each *_WEB_REDIRECT_URI key
// in the compose file, keyed by the key's name.
func declaredRedirects(t *testing.T, body string) map[string]string {
	t.Helper()
	// ${CUSTOMER_WEB_REDIRECT_URI:-http://127.0.0.1:18093/}
	pattern := regexp.MustCompile(`\$\{([A-Z_]+_WEB_REDIRECT_URI):-([^}]+)\}`)
	found := map[string]string{}
	for _, match := range pattern.FindAllStringSubmatch(body, -1) {
		found[match[1]] = match[2]
	}
	return found
}

// Fails if a frontend's default redirect URI is not registered on the realm.
//
// The symptom is a login that never leaves the provider: Keycloak answers
// invalid_redirect_uri before it even renders a password field, and the page
// it sends back is the provider's error page, not the app.
func TestEveryWebRedirectIsRegisteredInTheRealm(t *testing.T) {
	redirects := declaredRedirects(t, compose(t))
	if len(redirects) == 0 {
		t.Fatal("no *_WEB_REDIRECT_URI found in docker-compose.yml; the check would pass vacuously")
	}
	client := realmClient(t, "commerce-edge")
	registered := map[string]bool{}
	for _, uri := range asStrings(t, client["redirectUris"]) {
		registered[uri] = true
	}
	for key, uri := range redirects {
		// The realm registers a trailing `/*`; the redirect is an origin.
		withSuffix := strings.TrimSuffix(uri, "/") + "/*"
		if !registered[uri] && !registered[withSuffix] {
			t.Errorf("%s defaults to %s, which the realm's commerce-edge client does not register;"+
				" Keycloak refuses the redirect before the login form renders", key, uri)
		}
	}
}

// Fails if the realm registers a redirect whose port nothing publishes.
//
// The reverse direction is how the realm rots: a port is retired from compose
// but its callback stays registered, so a stale origin keeps being accepted.
//
// The check is by port, not by exact URL, because the two hosts are
// interchangeable for the same published port: compose defaults to
// `127.0.0.1:18093`, and a developer who sets `localhost:18093` in `.env` must
// still be able to log in. The dev servers and the Playwright suite own the
// remaining ports; compose does not publish those, so they are named here.
func TestTheRealmRegistersNoRedirectNothingPublishes(t *testing.T) {
	published := map[string]bool{}
	for _, uri := range declaredRedirects(t, compose(t)) {
		published[portOf(t, uri)] = true
	}
	for _, port := range []string{"5173", "5174", "5175", "5273", "5274", "5275"} {
		published[port] = true
	}
	client := realmClient(t, "commerce-edge")
	for _, uri := range asStrings(t, client["redirectUris"]) {
		parsed, err := url.Parse(uri)
		if err != nil {
			t.Errorf("%s is not a URL: %v", uri, err)
			continue
		}
		if parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost" {
			t.Errorf("the realm registers %s; only the local hosts belong in a dev realm export", uri)
			continue
		}
		if !published[parsed.Port()] {
			t.Errorf("the realm registers %s but nothing publishes port %s; a retired port still completes a login",
				uri, parsed.Port())
		}
	}
}

func portOf(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("%s is not a URL: %v", raw, err)
	}
	return parsed.Port()
}

// Fails if the post-logout callback list and the redirect list disagree.
//
// Keycloak keeps these as two separate lists, and signing out lands on the
// post-logout one. A port added to only the first signs in and then cannot
// sign out.
func TestPostLogoutRedirectsMatchTheLoginRedirects(t *testing.T) {
	client := realmClient(t, "commerce-edge")
	attributes, _ := client["attributes"].(map[string]any)
	list, _ := attributes["post.logout.redirect.uris"].(string)
	postLogout := map[string]bool{}
	for _, uri := range strings.Split(list, "##") {
		if uri != "" {
			postLogout[uri] = true
		}
	}
	for _, uri := range asStrings(t, client["redirectUris"]) {
		if !postLogout[uri] {
			t.Errorf("%s is a login redirect but not a post-logout redirect; sign-out would be refused", uri)
		}
	}
}

func asStrings(t *testing.T, value any) []string {
	t.Helper()
	raw, ok := value.([]any)
	if !ok {
		t.Fatalf("expected a JSON array, got %T", value)
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("expected a string element, got %T", item)
		}
		out = append(out, text)
	}
	return out
}
