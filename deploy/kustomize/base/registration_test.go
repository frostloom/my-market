// 集群里自助注册的开关。
//
// 页面显示不显示"注册新账号"由容器环境 VITE_OIDC_REGISTRATION 决定，
// 入口脚本把它写进 /config.js。三个前端 Deployment 都是同一个镜像、
// 同一份入口脚本，所以三个都必须拿到这个变量——漏掉一个，那一个应用
// 就永远看不到注册入口，而另外两个正常，看起来像"这个应用忘了做"。
//
// compose 那份的对应检查在 deploy/compose/registration_test.go。
package base_test

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// realmPath is the checked-in realm export, relative to this package. It is the
// same file both the compose stack and the kind smoke import, so the cluster's
// switch has to agree with it rather than with a copy.
const realmPath = "../../keycloak/realm/my-market-realm.json"

// Fails if a web Deployment does not pass the registration switch through.
//
// `envFrom` does not cover it: the ConfigMap key is WEB_OIDC_REGISTRATION and
// the container reads VITE_OIDC_REGISTRATION, so a workload that relies on
// envFrom alone gets neither.
func TestEveryWebDeploymentPassesTheRegistrationSwitch(t *testing.T) {
	for file, body := range manifests(t, ".") {
		for _, document := range deploymentDocuments(body) {
			if !webImage.MatchString(document) {
				continue
			}
			if !strings.Contains(document, "name: VITE_OIDC_REGISTRATION") {
				t.Errorf("%s: %s does not set VITE_OIDC_REGISTRATION; its page never offers sign-up",
					file, field(document, "name"))
			}
			if !strings.Contains(document, "key: WEB_OIDC_REGISTRATION") {
				t.Errorf("%s: %s sets VITE_OIDC_REGISTRATION from nothing; it must read WEB_OIDC_REGISTRATION",
					file, field(document, "name"))
			}
		}
	}
}

// Fails if the base ConfigMap does not carry the switch.
//
// The Deployment references it as optional, so a missing key renders, starts,
// and silently hides registration — the one failure mode `optional: true`
// exists for and the one that must not happen here.
func TestTheConfigMapCarriesTheRegistrationSwitch(t *testing.T) {
	body, ok := manifests(t, ".")["configmap.yaml"]
	if !ok {
		t.Fatal("configmap.yaml is missing")
	}
	if !strings.Contains(body, "WEB_OIDC_REGISTRATION:") {
		t.Fatal("the ConfigMap has no WEB_OIDC_REGISTRATION; every web pod would render a gate with no sign-up")
	}
}

// Fails if the cluster's switch disagrees with the realm's.
//
// Presence is not enough. A ConfigMap pinned to "off" against a realm with
// registrationAllowed true hides sign-up on every deployment built from this
// base while the realm keeps accepting it — the same drift the compose-side
// test exists to catch, in the other manifest.
func TestTheClusterRegistrationSwitchMatchesTheRealm(t *testing.T) {
	body := manifests(t, ".")["configmap.yaml"]
	match := regexp.MustCompile(`(?m)^\s*WEB_OIDC_REGISTRATION:\s*"?(\w+)"?\s*$`).FindStringSubmatch(body)
	if match == nil {
		t.Fatal("the ConfigMap has no WEB_OIDC_REGISTRATION value to compare")
	}
	clusterOpen := match[1] == "on"

	raw, err := os.ReadFile(realmPath)
	if err != nil {
		t.Fatal(err)
	}
	var realm struct {
		RegistrationAllowed *bool `json:"registrationAllowed"`
	}
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatalf("%s is not valid JSON: %v", realmPath, err)
	}
	if realm.RegistrationAllowed == nil {
		t.Fatalf("%s must declare registrationAllowed explicitly", realmPath)
	}

	if clusterOpen != *realm.RegistrationAllowed {
		t.Errorf("the ConfigMap sets WEB_OIDC_REGISTRATION=%q while the realm has registrationAllowed=%t; "+
			"every cluster built from this base would %s the link against a realm that %s it",
			match[1], *realm.RegistrationAllowed,
			map[bool]string{true: "offer", false: "hide"}[clusterOpen],
			map[bool]string{true: "accepts", false: "refuses"}[*realm.RegistrationAllowed])
	}
}
