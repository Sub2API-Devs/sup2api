package account

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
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

// AutomationDefaults returns the active global automation settings snapshot from codex-hub.
func (s *Service) AutomationDefaults() AutomationDefaults {
	st := s.EffectiveRemoteSettings()
	return AutomationDefaults{
		AutoResetEnabled:      st.EffectiveAutoResetEnabled(),
		AutoResetThresholdDir: st.EffectiveAutoResetThresholdDir(),
		AutoResetDays:         st.EffectiveAutoResetDays(),
		AutoCreditsEnabled:    st.EffectiveAutoCreditsEnabled(),
	}
}

// SetAccountOverride updates the L1 automation override for account id with a 5s TTL.
func (s *Service) SetAccountOverride(id int64, ov AccountOverride) {
	if s == nil || id <= 0 {
		return
	}
	exp := s.now().Add(l1CacheTTL)
	s.policyMu.Lock()
	s.policies[id] = policyEntry{override: ov, expiresAt: exp}
	s.policyMu.Unlock()
}

// UpsertAccountSettingsJSON updates the L1 automation override for account id with a 5s TTL.
func (s *Service) UpsertAccountSettingsJSON(id int64, raw string) {
	s.SetAccountOverride(id, ParseAccountOverride(raw))
}

// SyncAccountPolicies refreshes remote global settings (if stale) and per-account automation
// overrides from codex-hub POST /api/v1/accounts/summaries (falling back to default inherit
// overrides when Hub management settings are not configured).
func (s *Service) SyncAccountPolicies(ctx context.Context) {
	h := s.host()
	if h == nil {
		return
	}
	s.refreshRemoteSettingsIfStale(ctx)
	localIDs, okList := s.listAllLocalAccountIDs(ctx, h)
	if !okList {
		return
	}
	exp := s.now().Add(l1CacheTTL)
	defaultOv := AccountOverride{AutoResetMode: AutoModeInherit, AutoCreditsMode: AutoModeInherit}
	fresh := make(map[int64]policyEntry, len(localIDs))
	for _, id := range localIDs {
		fresh[id] = policyEntry{override: defaultOv, expiresAt: exp}
	}
	if hubBase, hubKey, okHub := validHubAdminConfig(s.settings()); okHub && len(localIDs) > 0 {
		targets := s.resolveSummaryTargets(ctx, localIDs)
		for start := 0; start < len(targets); start += 200 {
			end := min(start+200, len(targets))
			s.syncSummaryChunkPolicies(ctx, hubBase, hubKey, targets[start:end], exp, fresh)
		}
	}
	s.policyMu.Lock()
	s.policies = fresh
	s.policiesSyncedUntil = exp
	s.policyMu.Unlock()
}

// ResolvePolicy merges account id's in-memory override with global plugin settings in 0ms.
func (s *Service) ResolvePolicy(id int64) AccountAutomationPolicy {
	def := s.AutomationDefaults()
	ov := AccountOverride{AutoResetMode: AutoModeInherit, AutoCreditsMode: AutoModeInherit}
	if s != nil && id > 0 {
		s.policyMu.RLock()
		if cur, ok := s.policies[id]; ok {
			ov = cur.override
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
func (s *Service) HandleAutomationDefaults(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	s.refreshRemoteSettingsIfStale(ctx)
	return pluginsdk.DataResponse(s.AutomationDefaults()), nil
}

// HandleAutomationSummary serves POST /automation/summary, merging local Credits shield
// history with codex-hub's auto_history when Hub management settings are configured.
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
	if s.needsPolicySync(ids, s.now()) {
		s.SyncAccountPolicies(ctx)
	}
	creditsMap, err := loadCached(ctx, s.credits, ids)
	if err != nil {
		return pluginsdk.Unavailable("read the cache / 读取缓存失败: " + err.Error()), nil
	}
	histMap, err := s.LoadAutoHistories(ctx, ids)
	if err != nil {
		return pluginsdk.Unavailable("read the cache / 读取缓存失败: " + err.Error()), nil
	}
	hubHistories, hubCredits := s.fetchHubAutoHistories(ctx, ids)

	accounts := make(map[string]AccountAutomationSummary, len(ids))
	for _, id := range ids {
		k := accountKey(id)
		sum := AccountAutomationSummary{Policy: s.ResolvePolicy(id)}
		if cr, ok := creditsMap[k]; ok {
			cp := cr
			sum.Credits = &cp
		} else if hcr, okHub := hubCredits[id]; okHub {
			cp := hcr
			sum.Credits = &cp
		}
		merged := mergeAutoHistories(histMap[k], hubHistories[id])
		if len(merged) > 0 {
			first := merged[0]
			sum.LastEvent = &first
			if in.IncludeHistory {
				sum.History = merged
			}
		}
		accounts[k] = sum
	}
	return pluginsdk.DataResponse(AutomationSummaryResponse{
		Defaults: s.AutomationDefaults(),
		Accounts: accounts,
	}), nil
}

func (s *Service) needsPolicySync(ids []int64, now time.Time) bool {
	s.policyMu.RLock()
	defer s.policyMu.RUnlock()
	if now.Before(s.policiesSyncedUntil) {
		for _, id := range ids {
			if _, ok := s.policies[id]; !ok {
				return true
			}
		}
		return false
	}
	for _, id := range ids {
		e, ok := s.policies[id]
		if !ok || !now.Before(e.expiresAt) {
			return true
		}
	}
	return false
}

func (s *Service) fetchHubAutoHistories(
	ctx context.Context,
	ids []int64,
) (map[int64][]AutoHistoryEntry, map[int64]CreditsSnapshot) {
	hubBase, hubKey, ok := validHubAdminConfig(s.settings())
	if !ok || len(ids) == 0 || s.host() == nil {
		return nil, nil
	}
	targets := s.resolveSummaryTargets(ctx, ids)
	reqPayload, hasKeys := buildSummariesQueryPayload(targets, true)
	if !hasKeys {
		return nil, nil
	}
	r, err := s.sendHub(ctx, subhubclient.Request{
		Method: http.MethodPost, URL: hubBase + subhubclient.HubAccountsSummariesPath, Bearer: hubKey, Payload: reqPayload, Background: true,
	})
	if !hubSucceeded(r, err) {
		return nil, nil
	}
	return s.extractHubAutoHistories(ctx, targets, hubData(r.GetBody()))
}

func (s *Service) extractHubAutoHistories(
	ctx context.Context,
	targets []subBatchTarget,
	data gjson.Result,
) (map[int64][]AutoHistoryEntry, map[int64]CreditsSnapshot) {
	byID := data.Get("by_id")
	byKey := data.Get("by_key")
	histOut := make(map[int64][]AutoHistoryEntry, len(targets))
	credOut := make(map[int64]CreditsSnapshot, len(targets))
	nowUnix := s.now().Unix()

	for _, t := range targets {
		item := lookupSummaryItem(byID, byKey, t.remoteID, t.keyHash)
		if !item.IsObject() {
			continue
		}
		if itemID := item.Get("account_id").Int(); itemID > 0 {
			s.StoreHubBinding(ctx, t.localID, itemID, t.rawKey)
		}
		s.SetAccountOverride(t.localID, parseSummaryAccountOverride(item))
		if snap, okSnap := extractHubCreditsSnapshot(item, nowUnix); okSnap {
			credOut[t.localID] = snap
		}
		if ah := item.Get("auto_history"); ah.IsArray() {
			var entries []AutoHistoryEntry
			if json.Unmarshal([]byte(ah.Raw), &entries) == nil && len(entries) > 0 {
				histOut[t.localID] = entries
			}
		} else if le := item.Get("auto_last_event"); le.IsObject() {
			var single AutoHistoryEntry
			if json.Unmarshal([]byte(le.Raw), &single) == nil && single.Kind != "" {
				histOut[t.localID] = []AutoHistoryEntry{single}
			}
		}
	}
	return histOut, credOut
}

type autoHistDedupKey struct {
	kind   string
	ts     int64
	detail string
}

func mergeAutoHistories(local, remote []AutoHistoryEntry) []AutoHistoryEntry {
	if len(local) == 0 && len(remote) == 0 {
		return nil
	}
	combined := make([]AutoHistoryEntry, 0, len(local)+len(remote))
	combined = append(combined, local...)
	combined = append(combined, remote...)
	slices.SortStableFunc(combined, func(a, b AutoHistoryEntry) int {
		return cmp.Compare(b.TS, a.TS)
	})
	seen := make(map[autoHistDedupKey]bool, len(combined))
	out := make([]AutoHistoryEntry, 0, min(len(combined), maxAutoHistoryEntries))
	for _, e := range combined {
		if e.Kind == "" {
			continue
		}
		k := autoHistDedupKey{kind: e.Kind, ts: e.TS, detail: e.Detail}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, e)
		if len(out) >= maxAutoHistoryEntries {
			break
		}
	}
	return out
}
