package account

import (
	"context"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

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

// HasAccountPolicy reports whether account id has a cached automation policy override.
func (s *Service) HasAccountPolicy(id int64) bool {
	if s == nil || id <= 0 {
		return false
	}
	s.policyMu.RLock()
	_, ok := s.policies[id]
	s.policyMu.RUnlock()
	return ok
}

// SyncAccountPolicies refreshes all account settings overrides via Host.ListAccounts.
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

// ResolvePolicy merges account id's in-memory override with global settings in 0ms.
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
