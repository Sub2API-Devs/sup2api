package httpapi

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

type accountSummariesRequest struct {
	hubhttp.SummariesRequest
	IncludeAutoHistory *bool `json:"include_auto_history"`
}

type accountSummaryItemDTO struct {
	AccountID               int64                     `json:"account_id"`
	Email                   string                    `json:"email"`
	Plan                    string                    `json:"plan"`
	PlanType                string                    `json:"plan_type"`
	ChatGPTAccountID        string                    `json:"chatgpt_account_id"`
	Status                  string                    `json:"status"`
	HasProxy                bool                      `json:"has_proxy"`
	TokenExpiresAt          string                    `json:"token_expires_at,omitempty"`
	ActiveUntil             string                    `json:"active_until,omitempty"`
	SubscriptionActiveUntil string                    `json:"subscription_active_until,omitempty"`
	VerifiedAt              int64                     `json:"verified_at,omitempty"`
	SubscriptionVerifiedAt  string                    `json:"subscription_verified_at,omitempty"`
	InstallationID          string                    `json:"installation_id"`
	Originator              string                    `json:"originator"`
	UserAgent               string                    `json:"user_agent"`
	PinUserAgentVersion     bool                      `json:"pin_user_agent_version"`
	ResetCreditsAvailable   int                       `json:"reset_credits_available"`
	ResetCreditsUpdatedAt   int64                     `json:"reset_credits_updated_at,omitempty"`
	Credits                 creditsSummaryDTO         `json:"credits"`
	AutoResetMode           string                    `json:"auto_reset_mode"`
	AutoResetThresholdDir   string                    `json:"auto_reset_threshold_dir"`
	AutoResetDays           *float64                  `json:"auto_reset_days,omitempty"`
	AutoCreditsMode         string                    `json:"auto_credits_mode"`
	TelemetryMode           string                    `json:"telemetry_mode"`
	AutoLastEvent           *engine.AutoHistoryEntry  `json:"auto_last_event,omitempty"`
	AutoHistory             []engine.AutoHistoryEntry `json:"auto_history,omitempty"`
}

func (s *Server) handleAccountSummaries(c *gin.Context) {
	var req accountSummariesRequest
	if !hubhttp.BindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	found, err := hubhttp.LoadSummaries(ctx, s.store, req.SummariesRequest, func(v store.AccountView) int64 { return v.ID })
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	var histories map[int64][]engine.AutoHistoryEntry
	if len(found.IDs) > 0 && (req.IncludeAutoHistory == nil || *req.IncludeAutoHistory) {
		histories = s.eng.LoadAutoHistories(ctx, found.IDs)
	}
	hubhttp.RespondSummaries(c, found, func(v store.AccountView) accountSummaryItemDTO {
		return toAccountSummaryItemDTO(v, histories[v.ID])
	})
}

func toAccountSummaryItemDTO(v store.AccountView, history []engine.AutoHistoryEntry) accountSummaryItemDTO {
	var tokExp, activeUntil, verifiedAtRFC string
	var verifiedAtUnix, resetUpdated int64
	if v.TokenExpiresAt != nil {
		tokExp = v.TokenExpiresAt.UTC().Format(time.RFC3339)
	}
	if v.SubscriptionActiveUntil != nil {
		activeUntil = v.SubscriptionActiveUntil.UTC().Format(time.RFC3339)
	}
	if v.SubscriptionVerifiedAt != nil {
		verifiedAtUnix = v.SubscriptionVerifiedAt.Unix()
		verifiedAtRFC = v.SubscriptionVerifiedAt.UTC().Format(time.RFC3339)
	}
	if v.ResetCreditsUpdatedAt != nil {
		resetUpdated = v.ResetCreditsUpdatedAt.Unix()
	}
	var lastEvent *engine.AutoHistoryEntry
	if len(history) > 0 {
		cp := history[0]
		lastEvent = &cp
	}
	return accountSummaryItemDTO{
		AccountID:               v.ID,
		Email:                   v.Email,
		Plan:                    v.PlanType,
		PlanType:                v.PlanType,
		ChatGPTAccountID:        v.ChatGPTAccountID,
		Status:                  v.Status,
		HasProxy:                v.HasProxy,
		TokenExpiresAt:          tokExp,
		ActiveUntil:             activeUntil,
		SubscriptionActiveUntil: activeUntil,
		VerifiedAt:              verifiedAtUnix,
		SubscriptionVerifiedAt:  verifiedAtRFC,
		InstallationID:          v.InstallationID,
		Originator:              v.Originator,
		UserAgent:               v.UserAgent,
		PinUserAgentVersion:     v.PinUserAgentVersion,
		ResetCreditsAvailable:   v.ResetCreditsAvailable,
		ResetCreditsUpdatedAt:   resetUpdated,
		Credits: creditsSummaryDTO{
			HasCredits: v.CreditsHasCredits,
			Unlimited:  v.CreditsUnlimited,
			Balance:    v.CreditsBalance,
		},
		AutoResetMode:         v.AutoResetMode,
		AutoResetThresholdDir: v.AutoResetThresholdDir,
		AutoResetDays:         v.AutoResetDays,
		AutoCreditsMode:       v.AutoCreditsMode,
		TelemetryMode:         v.TelemetryMode,
		AutoLastEvent:         lastEvent,
		AutoHistory:           history,
	}
}
