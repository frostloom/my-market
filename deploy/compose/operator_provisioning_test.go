// 运营台开通脚本的部署契约。
//
// 运营台没有注册入口：账号只能由管理员开。开通需要三件事同时正确，
// 而它们分别在三处：
//
//  1. 脚本授予的角色（scripts/dev/provision-operator.sh）；
//  2. 该角色在 realm 里是 mfa-required 的组合角色；
//  3. 浏览器流程的 condUserRole 指向 mfa-required。
//
// 任何一处单独改坏都是静默的：账号能建、能登录、运营台页面能打开，
// 只是操作员没被要求第二因子。这正是 2026-12-10 发现的那个缺陷的形态
// （condUserRole 写成逗号串，Keycloak 查不到该角色，MFA 分支对所有人关闭），
// 而当时的文本断言在坏值上是通过的。所以这里查的是语义，不是子串。
package compose_test

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"
)

// The script must grant a role the realm declares, and that role must carry the
// MFA marker as a composite. A script that granted mfa-required directly would
// pass the second check and fail the first: mfa-required is a marker with no
// permissions behind it, so the account would be asked for TOTP and then
// refused by every operator endpoint.
func TestTheOperatorProvisionerGrantsTheRoleThatRequiresMfa(t *testing.T) {
	script, err := os.ReadFile("../../scripts/dev/provision-operator.sh")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^ROLE=(\S+)\s*$`).FindStringSubmatch(string(script))
	if match == nil {
		t.Fatal("scripts/dev/provision-operator.sh must set ROLE=... so this contract can check it")
	}
	granted := match[1]

	raw, err := os.ReadFile(realmPath)
	if err != nil {
		t.Fatal(err)
	}
	var realm struct {
		Roles struct {
			Realm []struct {
				Name       string `json:"name"`
				Composite  bool   `json:"composite"`
				Composites struct {
					Realm []string `json:"realm"`
				} `json:"composites"`
			} `json:"realm"`
		} `json:"roles"`
		AuthenticatorConfig []struct {
			Alias  string            `json:"alias"`
			Config map[string]string `json:"config"`
		} `json:"authenticatorConfig"`
	}
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatalf("%s is not valid JSON: %v", realmPath, err)
	}

	var conditionRole string
	for _, config := range realm.AuthenticatorConfig {
		if config.Alias == "mfa-role-condition" {
			conditionRole = config.Config["condUserRole"]
		}
	}
	if conditionRole == "" {
		t.Fatal("the realm declares no mfa-role-condition; the browser flow cannot branch on a role")
	}

	for _, role := range realm.Roles.Realm {
		if role.Name != granted {
			continue
		}
		if !role.Composite {
			t.Fatalf("the provisioner grants %q, which the realm declares as a plain role;"+
				" the account would never match %q and would sign in without a second factor",
				granted, conditionRole)
		}
		for _, child := range role.Composites.Realm {
			if child == conditionRole {
				return
			}
		}
		t.Fatalf("the provisioner grants %q, but that role does not composite %q,"+
			" which is what the browser flow's condition names; the operator would sign in"+
			" without a second factor. Composites: %v", granted, conditionRole, role.Composites.Realm)
	}

	t.Fatalf("the provisioner grants %q, which the realm does not declare", granted)
}

// The provisioner must force the first sign-in through both actions.
//
// A temporary password that is not marked temporary, or an operator who can
// enrol TOTP while keeping the password the administrator chose, leaves a
// shared secret valid indefinitely. The order matters too: TOTP before the
// password change binds the authenticator to a credential the operator does not
// own yet.
func TestTheOperatorProvisionerForcesAPasswordChangeBeforeTotp(t *testing.T) {
	script, err := os.ReadFile("../../scripts/dev/provision-operator.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)

	match := regexp.MustCompile(`"requiredActions":\s*\[([^\]]*)\]`).FindStringSubmatch(text)
	if match == nil {
		t.Fatal("the provisioner must set requiredActions on the account it creates")
	}
	actions := regexp.MustCompile(`"([A-Z_]+)"`).FindAllStringSubmatch(match[1], -1)
	var order []string
	for _, action := range actions {
		order = append(order, action[1])
	}
	if len(order) != 2 || order[0] != "UPDATE_PASSWORD" || order[1] != "CONFIGURE_TOTP" {
		t.Fatalf("requiredActions must be exactly [UPDATE_PASSWORD, CONFIGURE_TOTP] in that order,"+
			" was: %v", order)
	}

	// The payload is a Python dict literal in the script, so the boolean is
	// spelled True there and true in JSON; accept either.
	if !regexp.MustCompile(`"temporary":\s*(?i:true)`).MatchString(text) {
		t.Fatal("the credential must be temporary: a non-temporary one never forces the change" +
			" even with UPDATE_PASSWORD listed")
	}
}
