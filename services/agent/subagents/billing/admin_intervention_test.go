package billing

import (
	"testing"

	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/services/agent/subagents/actionstate"
)

func TestActionOwnedAllowsSignedAdminIntervention(t *testing.T) {
	rec := actionstate.Record{SubjectID: "buyer-1", SessionID: "sid-1", WorkspaceID: 7}
	admin := a2a.CallerContext{SubjectID: "admin-1", SessionID: "sid-1", WorkspaceID: 7, Source: "agent_admin", Roles: []string{"admin"}}
	if !actionOwned(rec, admin) {
		t.Fatal("signed admin caller rejected")
	}
	admin.SessionID = "sid-2"
	if actionOwned(rec, admin) {
		t.Fatal("admin caller crossed session boundary")
	}
	admin.SessionID = "sid-1"
	admin.Roles = []string{"customer"}
	if actionOwned(rec, admin) {
		t.Fatal("admin caller without admin role accepted")
	}
	forged := a2a.CallerContext{SubjectID: "admin-1", SessionID: "sid-1", WorkspaceID: 7, Source: "browser", Roles: []string{"admin"}}
	if actionOwned(rec, forged) {
		t.Fatal("non-admin source accepted admin override")
	}
}
