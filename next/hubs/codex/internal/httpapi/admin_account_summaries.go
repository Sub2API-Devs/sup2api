package httpapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

type accountSummariesRequest struct {
	AccountIDs         []int64  `json:"account_ids"`
	AccountAPIKeys     []string `json:"account_api_keys"`
	KeyHashes          []string `json:"key_hashes"`
	IncludeAutoHistory *bool    `json:"include_auto_history"`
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
	AutoLastEvent           *engine.AutoHistoryEntry  `json:"auto_last_event,omitempty"`
	AutoHistory             []engine.AutoHistoryEntry `json:"auto_history,omitempty"`
}

func (s *Server) handleAccountSummaries(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	var req accountSummariesRequest
	if !bindOptionalJSON(c, &req) {
		return
	}
	combinedKeys := make([]string, 0, len(req.AccountAPIKeys)+len(req.KeyHashes))
	combinedKeys = append(combinedKeys, req.AccountAPIKeys...)
	combinedKeys = append(combinedKeys, req.KeyHashes...)
	if len(combinedKeys) > maxSummaryKeysBatch || len(req.AccountIDs) > maxSummaryKeysBatch {
		hubhttp.RespondError(c, http.StatusBadRequest, "batch_too_large", "Too many accounts or keys in one batch / 单次查询账号或密钥数量超出上限")
		return
	}

	ctx := c.Request.Context()
	byHash, err := s.store.ListAccountsByKeyHashes(ctx, combinedKeys)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	idViews, err := s.store.ListAccountSummariesByIDs(ctx, req.AccountIDs)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}

	allViewsByID := make(map[int64]store.AccountView, len(idViews)+len(byHash))
	for _, v := range idViews {
		allViewsByID[v.ID] = v
	}
	for _, v := range byHash {
		allViewsByID[v.ID] = v
	}

	var histories map[int64][]engine.AutoHistoryEntry
	includeHist := req.IncludeAutoHistory == nil || *req.IncludeAutoHistory
	if includeHist && len(allViewsByID) > 0 {
		allIDs := make([]int64, 0, len(allViewsByID))
		for id := range allViewsByID {
			allIDs = append(allIDs, id)
		}
		histories = s.eng.LoadAutoHistories(ctx, allIDs)
	}

	byKey := make(map[string]accountSummaryItemDTO, len(byHash))
	for keyHash, v := range byHash {
		byKey[keyHash] = toAccountSummaryItemDTO(v, histories[v.ID])
	}

	byID := make(map[string]accountSummaryItemDTO, len(allViewsByID))
	for id, v := range allViewsByID {
		byID[strconv.FormatInt(id, 10)] = toAccountSummaryItemDTO(v, histories[id])
	}

	items := buildOrderedSummaryItems(req.AccountIDs, idViews, allViewsByID, histories)
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"items":  items,
		"by_id":  byID,
		"by_key": byKey,
	})
}

func buildOrderedSummaryItems(
	requestedIDs []int64,
	idViews []store.AccountView,
	allViewsByID map[int64]store.AccountView,
	histories map[int64][]engine.AutoHistoryEntry,
) []accountSummaryItemDTO {
	if len(requestedIDs) > 0 {
		seen := make(map[int64]bool, len(idViews))
		items := make([]accountSummaryItemDTO, 0, len(idViews))
		for _, id := range requestedIDs {
			v, ok := allViewsByID[id]
			if !ok || seen[id] {
				continue
			}
			seen[id] = true
			items = append(items, toAccountSummaryItemDTO(v, histories[id]))
		}
		return items
	}
	items := make([]accountSummaryItemDTO, 0, len(allViewsByID))
	for id, v := range allViewsByID {
		items = append(items, toAccountSummaryItemDTO(v, histories[id]))
	}
	return items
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
		AutoLastEvent:         lastEvent,
		AutoHistory:           history,
	}
}
