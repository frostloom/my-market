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
	"strings"
	"testing"
)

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
