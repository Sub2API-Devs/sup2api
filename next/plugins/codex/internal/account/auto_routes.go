package account

import (
	"context"
	"strconv"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// AccountAutomationSummary answers POST /automation/summary for one account.
type AccountAutomationSummary struct {
	Policy    AccountAutomationPolicy `json:"policy"`
	Credits   *CreditsSnapshot        `json:"credits,omitempty"`
	LastEvent *AutoHistoryEntry       `json:"last_event,omitempty"`
	History   []AutoHistoryEntry      `json:"history,omitempty"`
}

// AutomationSummaryRequest is the body of POST /automation/summary.
type AutomationSummaryRequest struct {
	AccountIDs     []int64 `json:"account_ids"`
	IncludeHistory bool    `json:"include_history"`
}

// AutomationSummaryResponse answers POST /automation/summary.
type AutomationSummaryResponse struct {
	Defaults AutomationDefaults                  `json:"defaults"`
	Accounts map[string]AccountAutomationSummary `json:"accounts"`
}

// AutomationDefaults returns the active global automation settings snapshot.
func (s *Service) AutomationDefaults() AutomationDefaults {
	st := s.settings()
	return AutomationDefaults{
		AutoResetEnabled:      st.EffectiveAutoResetEnabled(),
		AutoResetThresholdDir: st.EffectiveAutoResetThresholdDir(),
		AutoResetDays:         st.EffectiveAutoResetDays(),
		AutoCreditsEnabled:    st.EffectiveAutoCreditsEnabled(),
	}
}

// UpsertAccountSettingsJSON updates the in-memory automation override for account id.
func (s *Service) UpsertAccountSettingsJSON(id int64, raw string) {
	if s == nil || id <= 0 {
		return
	}
	ov := ParseAccountOverride(raw)
	s.policyMu.Lock()
	s.policies[id] = ov
	s.policyMu.Unlock()
}

// SyncAccountPolicies refreshes all account settings overrides via Host.ListAccounts
// (never calling Host.Account so zero credential-read audit_logs are written).
func (s *Service) SyncAccountPolicies(ctx context.Context) {
	h := s.host()
	if h == nil {
		return
	}
	fresh := make(map[int64]AccountOverride)
	cursor := ""
	for {
		list, next, err := h.ListAccounts(ctx, pluginsdk.AccountQuery{
			Cursor:          cursor,
			Limit:           200,
			IncludeInactive: true,
		})
		if err != nil {
			s.log().Debug("codex: list accounts for automation policies", "error", err.Error())
			return
		}
		for _, a := range list {
			if a.ID > 0 {
				fresh[a.ID] = ParseAccountOverride(a.SettingsJSON)
			}
		}
		if next == "" || next == cursor {
			break
		}
		cursor = next
	}
	s.policyMu.Lock()
	s.policies = fresh
	s.policyMu.Unlock()
}

// ResolvePolicy merges account id's in-memory override with global plugin settings in 0ms.
func (s *Service) ResolvePolicy(id int64) AccountAutomationPolicy {
	def := s.AutomationDefaults()
	ov := AccountOverride{AutoResetMode: AutoModeInherit, AutoCreditsMode: AutoModeInherit}
	if s != nil && id > 0 {
		s.policyMu.RLock()
		if cur, ok := s.policies[id]; ok {
			ov = cur
		}
		s.policyMu.RUnlock()
	}
	effReset := def.AutoResetEnabled
	switch ov.AutoResetMode {
	case AutoModeOn:
		effReset = true
	case AutoModeOff:
		effReset = false
	}
	effDir := def.AutoResetThresholdDir
	if ov.OverrideThresholdDir == persona.ThresholdDirGTE || ov.OverrideThresholdDir == persona.ThresholdDirLTE {
		effDir = ov.OverrideThresholdDir
	}
	effDays := def.AutoResetDays
	var outDays *float64
	if ov.OverrideDays != nil {
		d := *ov.OverrideDays
		effDays = d
		outDays = &d
	}
	effCredits := def.AutoCreditsEnabled
	switch ov.AutoCreditsMode {
	case AutoModeOn:
		effCredits = true
	case AutoModeOff:
		effCredits = false
	}
	return AccountAutomationPolicy{
		AutoResetMode:         ov.AutoResetMode,
		OverrideThresholdDir:  ov.OverrideThresholdDir,
		OverrideDays:          outDays,
		AutoCreditsMode:       ov.AutoCreditsMode,
		EffectiveAutoReset:    effReset,
		EffectiveThresholdDir: effDir,
		EffectiveDays:         effDays,
		EffectiveAutoCredits:  effCredits,
	}
}

// HandleAutomationDefaults serves GET /automation/defaults without writing audit_logs.
func (s *Service) HandleAutomationDefaults(_ context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	return pluginsdk.DataResponse(s.AutomationDefaults()), nil
}

// HandleAutomationSummary serves POST /automation/summary for up to manifest.MaxAccountBatch accounts.
func (s *Service) HandleAutomationSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	var in AutomationSummaryRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	ids := positiveUniqueIDs(in.AccountIDs)
	if len(ids) > manifest.MaxAccountBatch {
		return pluginsdk.BadRequest("account_ids", "max", "at most "+strconv.Itoa(manifest.MaxAccountBatch)+" accounts per request / 每次最多 "+strconv.Itoa(manifest.MaxAccountBatch)+" 个账号"), nil
	}
	if s.host() == nil {
		return errNotReady(), nil
	}
	if s.hasMissingPolicy(ids) {
		s.SyncAccountPolicies(ctx)
	}
	creditsMap, err := s.credits.LoadMany(ctx, ids)
	if err != nil {
		return pluginsdk.Unavailable("read the cache / 读取缓存失败: " + err.Error()), nil
	}
	histMap, err := s.LoadAutoHistories(ctx, ids)
	if err != nil {
		return pluginsdk.Unavailable("read the cache / 读取缓存失败: " + err.Error()), nil
	}
	accounts := make(map[string]AccountAutomationSummary, len(ids))
	for _, id := range ids {
		k := accountKey(id)
		sum := AccountAutomationSummary{Policy: s.ResolvePolicy(id)}
		if cr, ok := creditsMap[k]; ok {
			cp := cr
			sum.Credits = &cp
		}
		if h, ok := histMap[k]; ok && len(h) > 0 {
			first := h[0]
			sum.LastEvent = &first
			if in.IncludeHistory {
				sum.History = h
			}
		}
		accounts[k] = sum
	}
	return pluginsdk.DataResponse(AutomationSummaryResponse{
		Defaults: s.AutomationDefaults(),
		Accounts: accounts,
	}), nil
}

func (s *Service) hasMissingPolicy(ids []int64) bool {
	s.policyMu.RLock()
	defer s.policyMu.RUnlock()
	for _, id := range ids {
		if _, ok := s.policies[id]; !ok {
			return true
		}
	}
	return false
}
