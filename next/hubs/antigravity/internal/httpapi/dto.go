// Package httpapi mounts the antigravity-hub Gin HTTP server: Gemini data plane (/v1beta & /v1),
// single-account self endpoints, admin/OAuth/egress/quota management APIs, and embedded SPA.
package httpapi

import (
	"context"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
)

// AccountDTOIdentity holds identity, subscription tier, and proxy fields of AccountDTO.
type AccountDTOIdentity struct {
	ID             int64      `json:"id"`
	AccountID      int64      `json:"account_id"`
	Name           string     `json:"name"`
	AuthType       string     `json:"auth_type"`
	Email          string     `json:"email"`
	SubjectID      string     `json:"subject_id"`
	PlanType       string     `json:"plan_type"`
	PlanLabel      string     `json:"plan_label"`
	ProjectID      string     `json:"project_id"`
	KeyPrefix      string     `json:"key_prefix"`
	HasProxy       bool       `json:"has_proxy"`
	ProxyDisplay   string     `json:"proxy_display"`
	TokenExpiresAt *time.Time `json:"token_expires_at"`
}

// AccountDTOHealth holds status, ban/verify links, quota, egress, and family-group metadata of AccountDTO.
type AccountDTOHealth struct {
	Status          string                  `json:"status"`
	StatusReason    string                  `json:"status_reason"`
	BanCode         string                  `json:"ban_code"`
	VerifyURL       string                  `json:"verify_url"`
	AppealURL       string                  `json:"appeal_url"`
	WeeklyResetUnix int64                   `json:"weekly_reset_unix"`
	Quota           *engine.QuotaDTO        `json:"quota"`
	Egress          *engine.EgressReport    `json:"egress"`
	FamilyGroup     *engine.FamilyGroupInfo `json:"family_group"`
	SessionActive   bool                    `json:"session_active"`
}

// AccountDTOStats holds request telemetry and timestamps of AccountDTO.
type AccountDTOStats struct {
	TotalRequests int64      `json:"total_requests"`
	LastUsedAt    *time.Time `json:"last_used_at"`
	LastError     string     `json:"last_error"`
	LastErrorAt   *time.Time `json:"last_error_at"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// AccountDTO is the contract §2.1 #8 account representation shared across list, detail, self, and summaries.
type AccountDTO struct {
	AccountDTOIdentity
	AccountDTOHealth
	AccountDTOStats
}

type dtoEnricher struct {
	weeklyIdx *engine.WeeklyQuotaIndex
	egressIdx *engine.EgressPeerIndex
	settings  engine.HubSettings
	eng       *engine.Engine
}

func (s *Server) newDTOEnricher(ctx context.Context) *dtoEnricher {
	peers, _ := s.backend.ListAccountPeers(ctx)
	return &dtoEnricher{
		weeklyIdx: engine.BuildWeeklyQuotaIndex(peers),
		egressIdx: engine.BuildEgressPeerIndex(peers),
		settings:  s.eng.Settings(),
		eng:       s.eng,
	}
}

func (e *dtoEnricher) toDTO(v store.AccountView) AccountDTO {
	q := engine.ParseStoredQuotaJSON(v.QuotaJSON)
	resetUnix := resolveWeeklyResetFromQuota(v.WeeklyResetUnix, q)

	var eg *engine.EgressReport
	if storedEg := engine.ParseStoredEgressJSON(v.EgressJSON); storedEg != nil {
		ev := engine.EvaluateEgressReport(*storedEg, v.ProxyDisplay, v.ID, e.egressIdx, e.settings)
		eg = &ev
	}

	var fg *engine.FamilyGroupInfo
	if e.weeklyIdx != nil {
		fg = e.weeklyIdx.FamilyGroupFor(v.ID, resetUnix)
	}

	planLabel := v.PlanLabel
	if planLabel == "" && v.PlanType != "" {
		planLabel = engine.TierLabelFor(v.PlanType)
	}

	return AccountDTO{
		AccountDTOIdentity: AccountDTOIdentity{
			ID:             v.ID,
			AccountID:      v.ID,
			Name:           v.Name,
			AuthType:       v.AuthType,
			Email:          v.Email,
			SubjectID:      v.SubjectID,
			PlanType:       v.PlanType,
			PlanLabel:      planLabel,
			ProjectID:      v.ProjectID,
			KeyPrefix:      v.KeyPrefix,
			HasProxy:       v.HasProxy,
			ProxyDisplay:   v.ProxyDisplay,
			TokenExpiresAt: v.TokenExpiresAt,
		},
		AccountDTOHealth: AccountDTOHealth{
			Status:          v.Status,
			StatusReason:    v.StatusReason,
			BanCode:         v.BanCode,
			VerifyURL:       v.VerifyURL,
			AppealURL:       v.AppealURL,
			WeeklyResetUnix: resetUnix,
			Quota:           q,
			Egress:          eg,
			FamilyGroup:     fg,
			SessionActive:   e.eng != nil && e.eng.HasActiveSession(v.ID),
		},
		AccountDTOStats: AccountDTOStats{
			TotalRequests: v.TotalRequests,
			LastUsedAt:    v.LastUsedAt,
			LastError:     v.LastError,
			LastErrorAt:   v.LastErrorAt,
			CreatedAt:     v.CreatedAt,
			UpdatedAt:     v.UpdatedAt,
		},
	}
}

func resolveWeeklyResetFromQuota(stored int64, q *engine.QuotaDTO) int64 {
	if stored > 86400 || q == nil {
		return stored
	}
	for _, w := range q.Windows {
		if w.Key != "7d" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil && t.Unix() > 86400 {
			return t.Unix()
		}
	}
	return stored
}

func (s *Server) buildSingleAccountDTO(ctx context.Context, id int64) (*AccountDTO, error) {
	view, err := s.store.GetAccountViewByID(ctx, id)
	if err != nil {
		return nil, err
	}
	dto := s.newDTOEnricher(ctx).toDTO(*view)
	return &dto, nil
}
