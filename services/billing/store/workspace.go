package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AI workspace kinds and member roles. The workspace id is the existing
// Billing tenant id; the physical tenant_id column stays for migration
// compatibility while the API and new code expose workspace_id.
const (
	WorkspaceKindPersonal     = "PERSONAL"
	WorkspaceKindOrganization = "ORGANIZATION"

	WorkspaceRoleOwner          = "OWNER"
	WorkspaceRoleDeveloper      = "DEVELOPER"
	WorkspaceRoleBillingViewer  = "BILLING_VIEWER"
	WorkspaceMemberStatusActive = int8(0)
)

var (
	ErrWorkspaceInvalid     = errors.New("工作空间参数无效")
	ErrWorkspaceNotFound    = errors.New("工作空间不存在")
	ErrWorkspaceForbidden   = errors.New("无权访问该工作空间")
	ErrWorkspaceConflict    = errors.New("工作空间记录冲突")
	ErrWorkspaceKeyLimit    = errors.New("密钥数量已达上限")
	ErrWorkspaceKeyMissing  = errors.New("密钥不存在")
	ErrWorkspaceKeyNameUsed = errors.New("密钥名称已存在")
)

const personalWorkspacePrefix = "personal:"

type WorkspaceSummary struct {
	WorkspaceID uint64    `json:"workspace_id"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	Role        string    `json:"role"`
	Status      int8      `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
}

type WorkspaceAccess struct {
	WorkspaceID      uint64 `json:"workspace_id"`
	Kind             string `json:"kind"`
	Role             string `json:"role"`
	CanManageMembers bool   `json:"can_manage_members"`
	CanManageKeys    bool   `json:"can_manage_keys"`
	CanUseAI         bool   `json:"can_use_ai"`
	CanViewBilling   bool   `json:"can_view_billing"`
	CanManageBilling bool   `json:"can_manage_billing"`
	CanViewUsage     bool   `json:"can_view_usage"`
}

type WorkspaceMemberView struct {
	SubjectID          string    `json:"subject_id"`
	Role               string    `json:"role"`
	Status             int8      `json:"status"`
	InvitedBySubjectID string    `json:"invited_by_subject_id"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type ActorUsageStat struct {
	ActorSubjectID string `json:"actor_subject_id"`
	InputTokens    int64  `json:"input_tokens"`
	OutputTokens   int64  `json:"output_tokens"`
	CostCent       int64  `json:"cost_cent"`
	Calls          int64  `json:"calls"`
}

type KeyUsageStat struct {
	APIKeyID           uint64 `json:"api_key_id"`
	Name               string `json:"name"`
	KeyPrefix          string `json:"key_prefix"`
	CreatedBySubjectID string `json:"created_by_subject_id"`
	InputTokens        int64  `json:"input_tokens"`
	OutputTokens       int64  `json:"output_tokens"`
	CostCent           int64  `json:"cost_cent"`
	Calls              int64  `json:"calls"`
}

func validSubjectID(subjectID string) bool {
	return subjectID != "" && utf8.RuneCountInString(subjectID) <= 64 && strings.TrimSpace(subjectID) == subjectID
}

func validWorkspaceRole(role string) bool {
	return role == WorkspaceRoleOwner || role == WorkspaceRoleDeveloper || role == WorkspaceRoleBillingViewer
}

func workspaceAccess(workspaceID uint64, kind, role string) *WorkspaceAccess {
	access := &WorkspaceAccess{WorkspaceID: workspaceID, Kind: kind, Role: role}
	switch role {
	case WorkspaceRoleOwner:
		access.CanManageMembers = true
		access.CanManageKeys = true
		access.CanUseAI = true
		access.CanViewBilling = true
		access.CanManageBilling = true
		access.CanViewUsage = true
	case WorkspaceRoleDeveloper:
		access.CanManageKeys = true
		access.CanUseAI = true
		access.CanViewUsage = true
	case WorkspaceRoleBillingViewer:
		access.CanViewBilling = true
		access.CanViewUsage = true
	}
	return access
}

func personalWorkspaceName(subjectID string) string {
	name := personalWorkspacePrefix + subjectID
	if len(name) <= 64 {
		return name
	}
	sum := sha256.Sum256([]byte(subjectID))
	return personalWorkspacePrefix + hex.EncodeToString(sum[:24])
}

// EnsurePersonalWorkspace creates the subject's PERSONAL workspace and OWNER
// membership on first use. Repeated calls return the same workspace.
func (s *Store) EnsurePersonalWorkspace(ctx context.Context, subjectID string) (*WorkspaceSummary, error) {
	if !validSubjectID(subjectID) {
		return nil, ErrWorkspaceInvalid
	}
	name := personalWorkspaceName(subjectID)
	var summary WorkspaceSummary
	err := s.withAccountName(ctx, name, func(tx *gorm.DB) error {
		var tenant Tenant
		err := tx.Where("name = ?", name).First(&tenant).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			tenant = Tenant{Name: name, Kind: WorkspaceKindPersonal, CreatedBySubjectID: subjectID}
			if err := tx.Create(&tenant).Error; err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if tenant.Kind != WorkspaceKindPersonal {
			return ErrWorkspaceConflict
		}
		var member WorkspaceMember
		err = tx.Where("workspace_id = ? AND subject_id = ?", tenant.ID, subjectID).First(&member).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			member = WorkspaceMember{WorkspaceID: tenant.ID, SubjectID: subjectID, Role: WorkspaceRoleOwner, Status: WorkspaceMemberStatusActive}
			if err := tx.Create(&member).Error; err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if member.Role != WorkspaceRoleOwner || member.Status != WorkspaceMemberStatusActive {
			return ErrWorkspaceConflict
		}
		summary = WorkspaceSummary{WorkspaceID: tenant.ID, Name: tenant.Name, Kind: tenant.Kind, Role: member.Role, Status: tenant.Status, CreatedAt: tenant.CreatedAt}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &summary, nil
}

// CreateOrganizationWorkspace creates a shared workspace owned by subjectID.
func (s *Store) CreateOrganizationWorkspace(ctx context.Context, subjectID, name string) (*WorkspaceSummary, error) {
	if !validSubjectID(subjectID) {
		return nil, ErrWorkspaceInvalid
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 || strings.EqualFold(name, browserKeyName) ||
		strings.HasPrefix(strings.ToLower(name), personalWorkspacePrefix) {
		return nil, ErrWorkspaceInvalid
	}
	var tenant Tenant
	err := s.withAccountName(ctx, name, func(tx *gorm.DB) error {
		var existing Tenant
		err := tx.Where("name = ?", name).First(&existing).Error
		if err == nil {
			return ErrWorkspaceConflict
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		tenant = Tenant{Name: name, Kind: WorkspaceKindOrganization, CreatedBySubjectID: subjectID}
		if err := tx.Create(&tenant).Error; err != nil {
			return err
		}
		return tx.Create(&WorkspaceMember{WorkspaceID: tenant.ID, SubjectID: subjectID, Role: WorkspaceRoleOwner, Status: WorkspaceMemberStatusActive, InvitedBySubjectID: subjectID}).Error
	})
	if err != nil {
		return nil, err
	}
	return &WorkspaceSummary{WorkspaceID: tenant.ID, Name: tenant.Name, Kind: tenant.Kind, Role: WorkspaceRoleOwner, Status: tenant.Status, CreatedAt: tenant.CreatedAt}, nil
}

func (s *Store) ListWorkspaces(ctx context.Context, subjectID string) ([]WorkspaceSummary, error) {
	if !validSubjectID(subjectID) {
		return nil, ErrWorkspaceInvalid
	}
	rows, err := s.db.WithContext(ctx).
		Table("workspace_members AS wm").
		Select("t.id, t.name, t.kind, wm.role, t.status, t.created_at").
		Joins("JOIN tenants AS t ON t.id = wm.workspace_id").
		Where("wm.subject_id = ? AND wm.status = ? AND t.status = 0", subjectID, WorkspaceMemberStatusActive).
		Order("CASE WHEN t.kind = 'PERSONAL' THEN 0 ELSE 1 END, wm.id ASC").
		Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkspaceSummary, 0)
	for rows.Next() {
		var row WorkspaceSummary
		if err := rows.Scan(&row.WorkspaceID, &row.Name, &row.Kind, &row.Role, &row.Status, &row.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *Store) WorkspaceAccessFor(ctx context.Context, workspaceID uint64, subjectID string) (*WorkspaceAccess, error) {
	if workspaceID == 0 || !validSubjectID(subjectID) {
		return nil, ErrWorkspaceInvalid
	}
	var tenant Tenant
	if err := s.db.WithContext(ctx).First(&tenant, workspaceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrWorkspaceNotFound
		}
		return nil, err
	}
	if tenant.Status != 0 {
		return nil, ErrWorkspaceForbidden
	}
	var member WorkspaceMember
	err := s.db.WithContext(ctx).Where("workspace_id = ? AND subject_id = ? AND status = ?", workspaceID, subjectID, WorkspaceMemberStatusActive).First(&member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrWorkspaceForbidden
	}
	if err != nil {
		return nil, err
	}
	return workspaceAccess(workspaceID, tenant.Kind, member.Role), nil
}

// RedeemWorkspaceVoucher credits a workspace balance after confirming the actor
// may manage that workspace's billing. Only an OWNER holds that right; a
// billing viewer can read the balance without spending vouchers.
func (s *Store) RedeemWorkspaceVoucher(ctx context.Context, workspaceID uint64, actor, code string) (*VoucherRedemption, error) {
	access, err := s.WorkspaceAccessFor(ctx, workspaceID, actor)
	if err != nil {
		return nil, err
	}
	if !access.CanManageBilling {
		return nil, ErrWorkspaceForbidden
	}
	return s.RedeemBalanceVoucher(ctx, workspaceID, code)
}

// CancelWorkspaceSubscription stops renewal for the workspace's active
// recurring subscription, keeping the current cycle's entitlement.
func (s *Store) CancelWorkspaceSubscription(ctx context.Context, workspaceID uint64, actor string) (*CancelResult, error) {
	access, err := s.WorkspaceAccessFor(ctx, workspaceID, actor)
	if err != nil {
		return nil, err
	}
	if !access.CanManageBilling {
		return nil, ErrWorkspaceForbidden
	}
	return s.CancelSubscription(ctx, workspaceID)
}

func (s *Store) authorizeWorkspace(ctx context.Context, tx *gorm.DB, workspaceID uint64, actor string, check func(*WorkspaceAccess) bool) (*WorkspaceAccess, error) {
	if workspaceID == 0 || !validSubjectID(actor) {
		return nil, ErrWorkspaceInvalid
	}
	db := tx
	if db == nil {
		db = s.db
	}
	var tenant Tenant
	if err := db.WithContext(ctx).First(&tenant, workspaceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrWorkspaceNotFound
		}
		return nil, err
	}
	if tenant.Status != 0 {
		return nil, ErrWorkspaceForbidden
	}
	var member WorkspaceMember
	err := db.WithContext(ctx).Where("workspace_id = ? AND subject_id = ? AND status = ?", workspaceID, actor, WorkspaceMemberStatusActive).First(&member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrWorkspaceForbidden
	}
	if err != nil {
		return nil, err
	}
	access := workspaceAccess(workspaceID, tenant.Kind, member.Role)
	if check != nil && !check(access) {
		return nil, ErrWorkspaceForbidden
	}
	return access, nil
}

func (s *Store) ListWorkspaceMembers(ctx context.Context, workspaceID uint64, actor string) ([]WorkspaceMemberView, error) {
	if _, err := s.authorizeWorkspace(ctx, nil, workspaceID, actor, nil); err != nil {
		return nil, err
	}
	var rows []WorkspaceMember
	err := s.db.WithContext(ctx).Where("workspace_id = ?", workspaceID).Order("id ASC").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]WorkspaceMemberView, 0, len(rows))
	for _, row := range rows {
		out = append(out, WorkspaceMemberView{SubjectID: row.SubjectID, Role: row.Role, Status: row.Status, InvitedBySubjectID: row.InvitedBySubjectID, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt})
	}
	return out, nil
}

// lockWorkspace serializes membership mutations for one workspace. It runs
// before any consistent read in the transaction so the snapshot sees state
// committed by the previous holder of the lock.
func lockWorkspace(tx *gorm.DB, workspaceID uint64) error {
	var workspace Tenant
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").First(&workspace, workspaceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrWorkspaceNotFound
		}
		return err
	}
	return nil
}

func (s *Store) AddWorkspaceMember(ctx context.Context, workspaceID uint64, actor, memberSubjectID, role string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockWorkspace(tx, workspaceID); err != nil {
			return err
		}
		if _, err := s.authorizeWorkspace(ctx, tx, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanManageMembers }); err != nil {
			return err
		}
		if !validSubjectID(memberSubjectID) || !validWorkspaceRole(role) {
			return ErrWorkspaceInvalid
		}
		var existing WorkspaceMember
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("workspace_id = ? AND subject_id = ?", workspaceID, memberSubjectID).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return tx.Create(&WorkspaceMember{WorkspaceID: workspaceID, SubjectID: memberSubjectID, Role: role, Status: WorkspaceMemberStatusActive, InvitedBySubjectID: actor}).Error
		}
		if err != nil {
			return err
		}
		if existing.Status == WorkspaceMemberStatusActive {
			return ErrWorkspaceConflict
		}
		return tx.Model(&existing).Updates(map[string]any{"role": role, "status": WorkspaceMemberStatusActive, "invited_by_subject_id": actor}).Error
	})
}

func (s *Store) activeOwnerCount(tx *gorm.DB, workspaceID uint64, excludeSubject string) (int64, error) {
	var n int64
	err := tx.Model(&WorkspaceMember{}).Where("workspace_id = ? AND role = ? AND status = ? AND subject_id <> ?", workspaceID, WorkspaceRoleOwner, WorkspaceMemberStatusActive, excludeSubject).Count(&n).Error
	return n, err
}

func (s *Store) UpdateWorkspaceMemberRole(ctx context.Context, workspaceID uint64, actor, memberSubjectID, role string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockWorkspace(tx, workspaceID); err != nil {
			return err
		}
		if _, err := s.authorizeWorkspace(ctx, tx, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanManageMembers }); err != nil {
			return err
		}
		if !validSubjectID(memberSubjectID) || !validWorkspaceRole(role) {
			return ErrWorkspaceInvalid
		}
		var member WorkspaceMember
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("workspace_id = ? AND subject_id = ? AND status = ?", workspaceID, memberSubjectID, WorkspaceMemberStatusActive).First(&member).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkspaceConflict
			}
			return err
		}
		if member.Role == WorkspaceRoleOwner && role != WorkspaceRoleOwner {
			others, err := s.activeOwnerCount(tx, workspaceID, memberSubjectID)
			if err != nil {
				return err
			}
			if others == 0 {
				return ErrWorkspaceConflict
			}
		}
		return tx.Model(&member).Update("role", role).Error
	})
}

func (s *Store) RemoveWorkspaceMember(ctx context.Context, workspaceID uint64, actor, memberSubjectID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockWorkspace(tx, workspaceID); err != nil {
			return err
		}
		if _, err := s.authorizeWorkspace(ctx, tx, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanManageMembers }); err != nil {
			return err
		}
		if !validSubjectID(memberSubjectID) {
			return ErrWorkspaceInvalid
		}
		var member WorkspaceMember
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("workspace_id = ? AND subject_id = ? AND status = ?", workspaceID, memberSubjectID, WorkspaceMemberStatusActive).First(&member).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkspaceConflict
			}
			return err
		}
		if member.Role == WorkspaceRoleOwner {
			others, err := s.activeOwnerCount(tx, workspaceID, memberSubjectID)
			if err != nil {
				return err
			}
			if others == 0 {
				return ErrWorkspaceConflict
			}
		}
		return tx.Model(&member).Update("status", 1).Error
	})
}

func (s *Store) CreateWorkspaceAPIKey(ctx context.Context, workspaceID uint64, actor, name string) (string, DownstreamKey, error) {
	name = strings.TrimSpace(name)
	if workspaceID == 0 || actor == "" || name == "" || name == browserKeyName || utf8.RuneCountInString(name) > 64 {
		return "", DownstreamKey{}, ErrWorkspaceInvalid
	}
	var plain string
	var out DownstreamKey
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := s.authorizeWorkspace(ctx, tx, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanManageKeys }); err != nil {
			return err
		}
		var tenant Tenant
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&tenant, workspaceID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkspaceNotFound
			}
			return err
		}
		if tenant.Status != 0 {
			return ErrWorkspaceForbidden
		}
		var sameName APIKey
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND name = ? AND name <> ? AND status <> ?", workspaceID, name, browserKeyName, deletedAPIKeyStatus).
			First(&sameName).Error
		if err == nil {
			return ErrWorkspaceKeyNameUsed
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var n int64
		if err := tx.Model(&APIKey{}).Where("tenant_id = ? AND name <> ? AND status <> ?", workspaceID, browserKeyName, deletedAPIKeyStatus).Count(&n).Error; err != nil {
			return err
		}
		if n >= maxDownstreamKeys {
			return ErrWorkspaceKeyLimit
		}
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return err
		}
		plain = "sk-" + hex.EncodeToString(buf)
		row := APIKey{TenantID: workspaceID, KeyHash: portalTokenHash(plain), KeyPrefix: plain[:11], Name: name, CreatedBySubjectID: actor}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		out = DownstreamKey{ID: row.ID, Name: row.Name, KeyPrefix: row.KeyPrefix, Status: row.Status, CreatedBySubjectID: row.CreatedBySubjectID, CreatedAt: row.CreatedAt}
		return nil
	})
	if err != nil {
		return "", DownstreamKey{}, err
	}
	return plain, out, nil
}

func (s *Store) ListWorkspaceAPIKeys(ctx context.Context, workspaceID uint64, actor string) ([]DownstreamKey, error) {
	if _, err := s.authorizeWorkspace(ctx, nil, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanManageKeys }); err != nil {
		return nil, err
	}
	var rows []APIKey
	err := s.db.WithContext(ctx).Where("tenant_id = ? AND name <> ? AND status <> ?", workspaceID, browserKeyName, deletedAPIKeyStatus).Order("id desc").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]DownstreamKey, 0, len(rows))
	for _, row := range rows {
		out = append(out, DownstreamKey{ID: row.ID, Name: row.Name, KeyPrefix: row.KeyPrefix, Status: row.Status, CreatedBySubjectID: row.CreatedBySubjectID, CreatedAt: row.CreatedAt})
	}
	return out, nil
}

func (s *Store) SetWorkspaceAPIKeyStatus(ctx context.Context, workspaceID uint64, actor string, id uint64, next int8) error {
	var row APIKey
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockWorkspace(tx, workspaceID); err != nil {
			return err
		}
		if _, err := s.authorizeWorkspace(ctx, tx, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanManageKeys }); err != nil {
			return err
		}
		if next != 0 && next != 1 {
			return ErrWorkspaceInvalid
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND tenant_id = ? AND name <> ? AND status <> ?", id, workspaceID, browserKeyName, deletedAPIKeyStatus).
			First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkspaceKeyMissing
			}
			return err
		}
		return tx.Model(&row).Update("status", next).Error
	})
	if err != nil {
		return err
	}
	return s.ForgetAuthCache(ctx, row.KeyHash)
}

func (s *Store) DeleteWorkspaceAPIKey(ctx context.Context, workspaceID uint64, actor string, id uint64) error {
	if _, err := s.authorizeWorkspace(ctx, nil, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanManageKeys }); err != nil {
		return err
	}
	err := s.DeleteDownstreamAPIKey(ctx, workspaceID, id)
	if err != nil && err.Error() == "密钥不存在或不能删除" {
		return ErrWorkspaceKeyMissing
	}
	return err
}

// WorkspaceUsageByActor attributes settled usage to the actor that caused it.
func (s *Store) WorkspaceUsageByActor(ctx context.Context, workspaceID uint64, actor string, days int) ([]ActorUsageStat, error) {
	if _, err := s.authorizeWorkspace(ctx, nil, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanViewUsage }); err != nil {
		return nil, err
	}
	return s.usageByActor(ctx, workspaceID, days)
}

func (s *Store) usageByActor(ctx context.Context, workspaceID uint64, days int) ([]ActorUsageStat, error) {
	since, _ := consumptionRange(days)
	rows, err := s.db.WithContext(ctx).Model(&Bill{}).
		Select("COALESCE(actor_subject_id, '') AS actor_subject_id, "+
			"COALESCE(SUM(prompt_tokens),0) AS input_tokens, "+
			"COALESCE(SUM(completion_tokens),0) AS output_tokens, "+
			"COALESCE(SUM(actual_quota),0) AS cost_cent, COUNT(*) AS calls").
		Where("tenant_id = ? AND phase = ? AND status = ? AND created_at >= ?", workspaceID, PhaseSettle, StatusSettled, since).
		Group("actor_subject_id").Order("cost_cent DESC").Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ActorUsageStat, 0)
	for rows.Next() {
		var r ActorUsageStat
		if err := rows.Scan(&r.ActorSubjectID, &r.InputTokens, &r.OutputTokens, &r.CostCent, &r.Calls); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// WorkspaceUsageByKey attributes settled usage by API key and its issuer.
func (s *Store) WorkspaceUsageByKey(ctx context.Context, workspaceID uint64, actor string, days int) ([]KeyUsageStat, error) {
	if _, err := s.authorizeWorkspace(ctx, nil, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanViewUsage }); err != nil {
		return nil, err
	}
	since, _ := consumptionRange(days)
	rows, err := s.db.WithContext(ctx).Model(&Bill{}).
		Select("bills.api_key_id, COALESCE(api_keys.name, '') AS name, COALESCE(api_keys.key_prefix, '') AS key_prefix, "+
			"COALESCE(api_keys.created_by_subject_id, '') AS created_by_subject_id, "+
			"COALESCE(SUM(bills.prompt_tokens),0) AS input_tokens, "+
			"COALESCE(SUM(bills.completion_tokens),0) AS output_tokens, "+
			"COALESCE(SUM(bills.actual_quota),0) AS cost_cent, COUNT(*) AS calls").
		Joins("LEFT JOIN api_keys ON api_keys.id = bills.api_key_id").
		Where("bills.tenant_id = ? AND bills.phase = ? AND bills.status = ? AND bills.created_at >= ?", workspaceID, PhaseSettle, StatusSettled, since).
		Group("bills.api_key_id, api_keys.name, api_keys.key_prefix, api_keys.created_by_subject_id").
		Order("cost_cent DESC").Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]KeyUsageStat, 0)
	for rows.Next() {
		var r KeyUsageStat
		if err := rows.Scan(&r.APIKeyID, &r.Name, &r.KeyPrefix, &r.CreatedBySubjectID, &r.InputTokens, &r.OutputTokens, &r.CostCent, &r.Calls); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
