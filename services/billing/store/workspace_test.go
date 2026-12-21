package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	billingv1 "github.com/frostloom/my-market/pkg/proto/billing/v1"
)

func TestWorkspaceLifecycleAndRoles(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	owner := fmt.Sprintf("owner-%d", time.Now().UnixNano())
	dev := fmt.Sprintf("dev-%d", time.Now().UnixNano())
	viewer := fmt.Sprintf("viewer-%d", time.Now().UnixNano())

	personal, err := s.EnsurePersonalWorkspace(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.EnsurePersonalWorkspace(ctx, owner)
	if err != nil || again.WorkspaceID != personal.WorkspaceID {
		t.Fatalf("personal workspace not idempotent: %+v %v", again, err)
	}
	if personal.Kind != WorkspaceKindPersonal || personal.Role != WorkspaceRoleOwner {
		t.Fatalf("personal workspace = %+v", personal)
	}

	org, err := s.CreateOrganizationWorkspace(ctx, owner, "org-"+owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, owner, dev, WorkspaceRoleDeveloper); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, owner, viewer, WorkspaceRoleBillingViewer); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, owner, dev, WorkspaceRoleDeveloper); !errors.Is(err, ErrWorkspaceConflict) {
		t.Fatalf("duplicate member err = %v", err)
	}

	devAccess, err := s.WorkspaceAccessFor(ctx, org.WorkspaceID, dev)
	if err != nil || devAccess.Kind != WorkspaceKindOrganization || !devAccess.CanUseAI || !devAccess.CanManageKeys || devAccess.CanManageMembers || devAccess.CanViewBilling {
		t.Fatalf("developer access = %+v err=%v", devAccess, err)
	}
	viewerAccess, err := s.WorkspaceAccessFor(ctx, org.WorkspaceID, viewer)
	if err != nil || viewerAccess.CanUseAI || viewerAccess.CanManageKeys || !viewerAccess.CanViewBilling {
		t.Fatalf("viewer access = %+v err=%v", viewerAccess, err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, dev, "other-"+dev, WorkspaceRoleDeveloper); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("developer added member: %v", err)
	}
	if _, _, err := s.CreateWorkspaceAPIKey(ctx, org.WorkspaceID, viewer, "viewer-key"); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("viewer created key: %v", err)
	}

	plain, key, err := s.CreateWorkspaceAPIKey(ctx, org.WorkspaceID, dev, "dev-key")
	if err != nil {
		t.Fatal(err)
	}
	if key.CreatedBySubjectID != dev {
		t.Fatalf("key creator = %q, want %q", key.CreatedBySubjectID, dev)
	}
	stored, err := s.ValidateAPIKey(ctx, portalTokenHash(plain))
	if err != nil || stored == nil || stored.CreatedBySubjectID != dev || stored.TenantID != org.WorkspaceID {
		t.Fatalf("validated key = %+v err=%v", stored, err)
	}
	if err := s.SetWorkspaceAPIKeyStatus(ctx, org.WorkspaceID, viewer, key.ID, 1); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("viewer changed key: %v", err)
	}
	if err := s.SetWorkspaceAPIKeyStatus(ctx, org.WorkspaceID, dev, key.ID, 1); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ValidateAPIKey(ctx, portalTokenHash(plain)); err != nil || got != nil {
		t.Fatalf("disabled key still accepted: %+v %v", got, err)
	}
	if err := s.db.Model(&WorkspaceMember{}).Where("workspace_id = ? AND subject_id = ?", org.WorkspaceID, viewer).Update("status", 1).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceAccessFor(ctx, org.WorkspaceID, viewer); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("disabled member still has access: %v", err)
	}
	if err := s.RemoveWorkspaceMember(ctx, org.WorkspaceID, owner, dev); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceAccessFor(ctx, org.WorkspaceID, dev); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("removed member still has access: %v", err)
	}
	if err := s.UpdateWorkspaceMemberRole(ctx, org.WorkspaceID, owner, owner, WorkspaceRoleBillingViewer); !errors.Is(err, ErrWorkspaceConflict) {
		t.Fatalf("last owner demoted: %v", err)
	}
	if err := s.db.Model(&Tenant{}).Where("id = ?", org.WorkspaceID).Update("status", 1).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceAccessFor(ctx, org.WorkspaceID, owner); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("disabled workspace still grants access: %v", err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, owner, "disabled-"+dev, WorkspaceRoleDeveloper); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("disabled workspace still allows member writes: %v", err)
	}
}

func TestReserveAttributionFlowsToSettleAndUsageViews(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	seedMockModel(t, s)
	tenantID := seedTenant(t, s, 1000)
	actor := fmt.Sprintf("actor-%d", time.Now().UnixNano())
	req := reserveReq(fmt.Sprintf("rid-attr-%d", time.Now().UnixNano()), tenantID, 84)
	req.ActorSubjectId = actor
	req.Source = "browser"
	if _, err := s.Reserve(ctx, req); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	var reserve Bill
	if err := s.db.Where("request_id = ? AND phase = ?", req.RequestId, PhaseReserve).First(&reserve).Error; err != nil {
		t.Fatal(err)
	}
	if reserve.ActorSubjectID != actor || reserve.Source != "browser" {
		t.Fatalf("reserve attribution = %q/%q", reserve.ActorSubjectID, reserve.Source)
	}
	if err := s.ReportUsage(ctx, &billingv1.ReportUsageRequest{RequestId: req.RequestId, PromptTokens: 50, CompletionTokens: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Settle(ctx, &billingv1.SettleRequest{RequestId: req.RequestId}); err != nil {
		t.Fatal(err)
	}
	var settle Bill
	if err := s.db.Where("request_id = ? AND phase = ?", req.RequestId, PhaseSettle).First(&settle).Error; err != nil {
		t.Fatal(err)
	}
	if settle.ActorSubjectID != actor || settle.Source != "browser" {
		t.Fatalf("settle attribution = %q/%q", settle.ActorSubjectID, settle.Source)
	}

	// Seed a member for the workspace so the authorized usage query runs.
	if err := s.db.Create(&WorkspaceMember{WorkspaceID: tenantID, SubjectID: actor, Role: WorkspaceRoleOwner}).Error; err != nil {
		t.Fatal(err)
	}
	byActor, err := s.WorkspaceUsageByActor(ctx, tenantID, actor, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(byActor) != 1 || byActor[0].ActorSubjectID != actor || byActor[0].Calls != 1 || byActor[0].CostCent != 150 {
		t.Fatalf("by actor = %+v", byActor)
	}
	byKey, err := s.WorkspaceUsageByKey(ctx, tenantID, actor, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(byKey) != 1 || byKey[0].APIKeyID != 1 || byKey[0].Calls != 1 || byKey[0].CostCent != 150 {
		t.Fatalf("by key = %+v", byKey)
	}
}

func TestWorkspaceBillingRequiresOwnerAndRedeemsVoucher(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	owner := fmt.Sprintf("owner-%d", time.Now().UnixNano())
	dev := fmt.Sprintf("dev-%d", time.Now().UnixNano())
	viewer := fmt.Sprintf("viewer-%d", time.Now().UnixNano())
	org, err := s.CreateOrganizationWorkspace(ctx, owner, "org-billing-"+owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, owner, dev, WorkspaceRoleDeveloper); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, owner, viewer, WorkspaceRoleBillingViewer); err != nil {
		t.Fatal(err)
	}
	ownerAccess, err := s.WorkspaceAccessFor(ctx, org.WorkspaceID, owner)
	if err != nil || !ownerAccess.CanManageBilling {
		t.Fatalf("owner access = %+v err=%v", ownerAccess, err)
	}
	devAccess, err := s.WorkspaceAccessFor(ctx, org.WorkspaceID, dev)
	if err != nil || devAccess.CanManageBilling {
		t.Fatalf("developer access = %+v err=%v", devAccess, err)
	}
	viewerAccess, err := s.WorkspaceAccessFor(ctx, org.WorkspaceID, viewer)
	if err != nil || viewerAccess.CanManageBilling || !viewerAccess.CanViewBilling {
		t.Fatalf("viewer access = %+v err=%v", viewerAccess, err)
	}

	issued, err := s.CreateBalanceVouchers(ctx, 10, 1, 30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemWorkspaceVoucher(ctx, org.WorkspaceID, dev, issued[0].Code); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("developer redeemed voucher: %v", err)
	}
	if _, err := s.RedeemWorkspaceVoucher(ctx, org.WorkspaceID, viewer, issued[0].Code); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("billing viewer redeemed voucher: %v", err)
	}
	if _, err := s.CancelWorkspaceSubscription(ctx, org.WorkspaceID, viewer); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("billing viewer cancelled subscription: %v", err)
	}
	redeemed, err := s.RedeemWorkspaceVoucher(ctx, org.WorkspaceID, owner, issued[0].Code)
	if err != nil || redeemed.AmountCent != 1000 || redeemed.BalanceCent != 1000 || redeemed.AlreadyRedeemed {
		t.Fatalf("owner redeem = %+v err=%v", redeemed, err)
	}
	again, err := s.RedeemWorkspaceVoucher(ctx, org.WorkspaceID, owner, issued[0].Code)
	if err != nil || !again.AlreadyRedeemed || again.BalanceCent != 1000 {
		t.Fatalf("owner retry = %+v err=%v", again, err)
	}
	if _, err := s.CancelWorkspaceSubscription(ctx, org.WorkspaceID, owner); err == nil {
		t.Fatal("cancel without an active recurring subscription succeeded")
	}
}

func TestWorkspaceReservedPersonalNameAndLongSubject(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	owner := fmt.Sprintf("owner-%d", time.Now().UnixNano())
	for _, name := range []string{"personal:victim", "Personal:victim"} {
		if _, err := s.CreateOrganizationWorkspace(ctx, owner, name); !errors.Is(err, ErrWorkspaceInvalid) {
			t.Fatalf("reserved workspace name %q err = %v, want ErrWorkspaceInvalid", name, err)
		}
	}
	longSubject := fmt.Sprintf("%064d", time.Now().UnixNano())[:64]
	personal, err := s.EnsurePersonalWorkspace(ctx, longSubject)
	if err != nil {
		t.Fatalf("long subject personal workspace: %v", err)
	}
	if len(personal.Name) > 64 {
		t.Fatalf("personal workspace name length = %d, want <= 64", len(personal.Name))
	}
}

func TestWorkspaceUnknownReturnsNotFound(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	owner := fmt.Sprintf("owner-%d", time.Now().UnixNano())
	const unknown uint64 = 999999999
	if _, err := s.WorkspaceAccessFor(ctx, unknown, owner); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("access unknown workspace err = %v, want ErrWorkspaceNotFound", err)
	}
	if _, err := s.ListWorkspaceMembers(ctx, unknown, owner); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("members unknown workspace err = %v, want ErrWorkspaceNotFound", err)
	}
}

func TestWorkspaceKeyStatusAndMissingKey(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	owner := fmt.Sprintf("owner-%d", time.Now().UnixNano())
	org, err := s.CreateOrganizationWorkspace(ctx, owner, "org-keys-"+owner)
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := s.CreateWorkspaceAPIKey(ctx, org.WorkspaceID, owner, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceAPIKeyStatus(ctx, org.WorkspaceID, owner, key.ID, 2); !errors.Is(err, ErrWorkspaceInvalid) {
		t.Fatalf("invalid status err = %v, want ErrWorkspaceInvalid", err)
	}
	if err := s.SetWorkspaceAPIKeyStatus(ctx, org.WorkspaceID, owner, key.ID, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteWorkspaceAPIKey(ctx, org.WorkspaceID, owner, key.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceAPIKeyStatus(ctx, org.WorkspaceID, owner, key.ID, 0); !errors.Is(err, ErrWorkspaceKeyMissing) {
		t.Fatalf("revived deleted key err = %v, want ErrWorkspaceKeyMissing", err)
	}
	if err := s.DeleteWorkspaceAPIKey(ctx, org.WorkspaceID, owner, key.ID); err != nil {
		t.Fatalf("repeated delete err = %v, want nil", err)
	}
	if err := s.DeleteWorkspaceAPIKey(ctx, org.WorkspaceID, owner, 999999999); !errors.Is(err, ErrWorkspaceKeyMissing) {
		t.Fatalf("missing key delete err = %v, want ErrWorkspaceKeyMissing", err)
	}
}

func TestWorkspaceKeyNameIsUniquePerWorkspace(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	owner := fmt.Sprintf("owner-%d", time.Now().UnixNano())
	org, err := s.CreateOrganizationWorkspace(ctx, owner, "org-keynames-"+owner)
	if err != nil {
		t.Fatal(err)
	}
	_, first, err := s.CreateWorkspaceAPIKey(ctx, org.WorkspaceID, owner, "shared-name")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateWorkspaceAPIKey(ctx, org.WorkspaceID, owner, "shared-name"); !errors.Is(err, ErrWorkspaceKeyNameUsed) {
		t.Fatalf("duplicate key name err = %v, want ErrWorkspaceKeyNameUsed", err)
	}
	if err := s.SetWorkspaceAPIKeyStatus(ctx, org.WorkspaceID, owner, first.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateWorkspaceAPIKey(ctx, org.WorkspaceID, owner, "shared-name"); !errors.Is(err, ErrWorkspaceKeyNameUsed) {
		t.Fatalf("disabled duplicate key name err = %v, want ErrWorkspaceKeyNameUsed", err)
	}
	if err := s.DeleteWorkspaceAPIKey(ctx, org.WorkspaceID, owner, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateWorkspaceAPIKey(ctx, org.WorkspaceID, owner, "shared-name"); err != nil {
		t.Fatalf("reuse deleted key name: %v", err)
	}
}

func TestWorkspaceMemberValidationRunsAfterAuthorization(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	owner := fmt.Sprintf("owner-%d", time.Now().UnixNano())
	outsider := fmt.Sprintf("outsider-%d", time.Now().UnixNano())
	org, err := s.CreateOrganizationWorkspace(ctx, owner, "org-auth-order-"+owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, outsider, "bad subject", "BAD"); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("outsider invalid member err = %v, want ErrWorkspaceForbidden", err)
	}
	if err := s.UpdateWorkspaceMemberRole(ctx, org.WorkspaceID, outsider, "bad subject", "BAD"); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("outsider invalid role err = %v, want ErrWorkspaceForbidden", err)
	}
	if err := s.RemoveWorkspaceMember(ctx, org.WorkspaceID, outsider, "bad subject"); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("outsider invalid subject err = %v, want ErrWorkspaceForbidden", err)
	}
	if err := s.SetWorkspaceAPIKeyStatus(ctx, org.WorkspaceID, outsider, 1, 9); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("outsider invalid status err = %v, want ErrWorkspaceForbidden", err)
	}
	const unknown uint64 = 999999999
	if err := s.AddWorkspaceMember(ctx, unknown, owner, "bad subject", "BAD"); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("unknown workspace member err = %v, want ErrWorkspaceNotFound", err)
	}
}

func TestAuditHistoryArgsNormalizeToObjectOrNull(t *testing.T) {
	for _, raw := range []string{`[1,2]`, `"text"`, `123`, `true`, `{bad`} {
		if got := string(normalizeAuditHistoryArgs(raw)); got != "null" {
			t.Fatalf("args %q normalized to %s, want null", raw, got)
		}
	}
	if got := string(normalizeAuditHistoryArgs(`{"a":1}`)); got != `{"a":1}` {
		t.Fatalf("object args normalized to %s", got)
	}
	if got := string(normalizeAuditHistoryArgs("")); got != "{}" {
		t.Fatalf("empty args normalized to %s, want {}", got)
	}
}
