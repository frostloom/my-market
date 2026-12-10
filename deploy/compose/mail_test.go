// 邮件接收器的部署契约。
//
// 密码找回是唯一一条"服务端必须主动发信"的流程：realm 里 resetPasswordAllowed
// 开着，登录页就一定有"忘记密码"，而 Keycloak 的 SMTP 是 realm 属性——设置
// KC_SPI_EMAIL_SMTP_* 环境变量没有任何效果（实测 26.4.2）。所以 realm 导入文件里
// 写死了一个主机名，这个主机必须由 compose 提供。
//
// 缺了它不会有任何报错：重置请求照常返回"请查收邮件"，Keycloak 在服务端抛异常，
// 买家永远等不到那封信。这类"界面在骗人"的失败只能靠契约测试挡住。
package compose_test

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"
)

// realmSMTPServer returns the realm's smtpServer block.
func realmSMTPServer(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(realmPath)
	if err != nil {
		t.Fatal(err)
	}
	var realm struct {
		SMTPServer map[string]any `json:"smtpServer"`
	}
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatalf("%s is not valid JSON: %v", realmPath, err)
	}
	return realm.SMTPServer
}

// Fails if the realm's mail host is not a service the stack defines.
//
// The name is a container DNS name in one stack and a hostname in the other;
// in both it must resolve to something that speaks SMTP, or the reset mail is
// silently dropped.
func TestTheRealmMailHostIsAStackService(t *testing.T) {
	smtp := realmSMTPServer(t)
	host, _ := smtp["host"].(string)
	if host == "" {
		t.Fatal("the realm has no smtpServer host; password recovery cannot send anything")
	}

	// The stack compose defines the service; the keycloak-only compose also
	// has to, because a developer who starts only the identity provider still
	// needs a reset link to arrive.
	for _, file := range []string{"docker-compose.yml", "../keycloak/compose.yml"} {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		defined := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(host) + `:\s*$`).Match(body)
		if !defined {
			t.Errorf("%s defines no service named %q, which the realm's smtpServer points at;"+
				" reset mail would be dropped while the page says to check an inbox", file, host)
		}
	}
}

// Fails if the realm's SMTP port is not the port the mail service listens on.
//
// The two numbers are written in two files, and a mismatch is the same silent
// failure as a missing host: Keycloak reports success to the browser and the
// connection is refused on the server.
func TestTheRealmMailPortMatchesTheService(t *testing.T) {
	smtp := realmSMTPServer(t)
	host, _ := smtp["host"].(string)
	port, _ := smtp["port"].(string)
	if port == "" {
		t.Fatal("the realm's smtpServer has no port")
	}

	body, err := os.ReadFile("../keycloak/compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	// The service block's container port, from its "<host>:<container>" mapping.
	block := regexp.MustCompile(`(?s)\n  ` + regexp.QuoteMeta(host) + `:\n(.*?)(?:\n  \S|\z)`).FindStringSubmatch(string(body))
	if block == nil {
		t.Fatalf("../keycloak/compose.yml defines no %q service to compare the port with", host)
	}
	// A published mapping is "<host-ip>:<host-port>:<container-port>"; the host
	// side may be an address with dots, so it cannot be matched as digits.
	listens := regexp.MustCompile(`-\s*"?[^"\s]*:(\d+)"?`).FindAllStringSubmatch(block[1], -1)
	for _, match := range listens {
		if match[1] == port {
			return
		}
	}
	t.Errorf("the realm sends mail to %s:%s, but that service publishes no container port %s;"+
		" the reset request is accepted and the send fails", host, port, port)
}
