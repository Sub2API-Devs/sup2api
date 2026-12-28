package account

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type subBatchTarget struct {
	localID     int64
	remoteID    int64
	rawKey      string
	keyHash     string
	fallbackSub Subscription
}

func buildSummariesQueryPayload(targets []subBatchTarget, includeHistory bool) (map[string]any, bool) {
	var remIDs []int64
	var rawKeys, hashes []string
	seenID := map[int64]bool{}
	seenKey := map[string]bool{}
	seenHash := map[string]bool{}

	for _, t := range targets {
		if t.remoteID > 0 && !seenID[t.remoteID] {
			seenID[t.remoteID] = true
			remIDs = append(remIDs, t.remoteID)
		}
		if t.rawKey != "" && !seenKey[t.rawKey] {
			seenKey[t.rawKey] = true
			rawKeys = append(rawKeys, t.rawKey)
		}
		if t.keyHash != "" && !seenHash[t.keyHash] {
			seenHash[t.keyHash] = true
			hashes = append(hashes, t.keyHash)
		}
	}
	if len(remIDs) == 0 && len(rawKeys) == 0 && len(hashes) == 0 {
		return nil, false
	}
	body := map[string]any{"include_auto_history": includeHistory}
	if len(remIDs) > 0 {
		body["account_ids"] = remIDs
	}
	if len(rawKeys) > 0 {
		body["account_api_keys"] = rawKeys
	}
	if len(hashes) > 0 {
		body["key_hashes"] = hashes
	}
	return body, true
}

func lookupSummaryItem(byID, byKey gjson.Result, remoteID int64, keyHash string) gjson.Result {
	if remoteID > 0 && byID.IsObject() {
		if item := byID.Get(strconv.FormatInt(remoteID, 10)); item.IsObject() {
			return item
		}
	}
	if keyHash != "" && byKey.IsObject() {
		if item := byKey.Get(keyHash); item.IsObject() {
			return item
		}
	}
	return gjson.Result{}
}

func hasHubResetCreditsTimestamp(upd gjson.Result) bool {
	if !upd.Exists() || upd.Type == gjson.Null {
		return false
	}
	if upd.Type == gjson.Number {
		return upd.Int() > 0
	}
	return strings.TrimSpace(upd.Str) != ""
}

func extractHubCreditsSnapshot(accObj gjson.Result, nowUnix int64) (CreditsSnapshot, bool) {
	hasCr := accObj.Get("credits_has_credits").Bool() || accObj.Get("credits.has_credits").Bool()
	unlim := accObj.Get("credits_unlimited").Bool() || accObj.Get("credits.unlimited").Bool()
	bal := cmp.Or(
		strings.TrimSpace(accObj.Get("credits_balance").Str),
		strings.TrimSpace(accObj.Get("credits.balance").Str),
	)
	if !hasCr && !unlim && bal == "" {
		return CreditsSnapshot{}, false
	}
	return CreditsSnapshot{
		HasCredits: hasCr,
		Unlimited:  unlim,
		Balance:    bal,
		UpdatedAt:  nowUnix,
	}, true
}

func (s *Service) resolveSummaryTargets(ctx context.Context, ids []int64) []subBatchTarget {
	if s == nil || len(ids) == 0 || s.host() == nil {
		return nil
	}
	bindings := s.LoadHubBindingsMany(ctx, ids)
	targets := make([]subBatchTarget, 0, len(ids))
	for _, id := range ids {
		b, hasBind := bindings[id]
		if hasBind && (b.RemoteAccountID > 0 || b.KeyHash != "") {
			targets = append(targets, subBatchTarget{localID: id, remoteID: b.RemoteAccountID, keyHash: b.KeyHash})
			continue
		}
		acc, err := s.host().Account(ctx, id)
		if err != nil || acc == nil {
			continue
		}
		creds, _ := ParseCredentials(acc.GetCredentialsJson())
		rawKey := cleanUnmaskedSecret(creds.AccountAPIKey)
		var kh string
		if rawKey != "" {
			kh = hashAccountKey(rawKey)
		}
		s.StoreHubBinding(ctx, id, creds.RemoteAccountID, rawKey)
		targets = append(targets, subBatchTarget{
			localID:  id,
			remoteID: creds.RemoteAccountID,
			rawKey:   rawKey,
			keyHash:  kh,
		})
	}
	return targets
}

func parseSummaryAccountOverride(item gjson.Result) AccountOverride {
	ov := AccountOverride{AutoResetMode: AutoModeInherit, AutoCreditsMode: AutoModeInherit}
	if !item.IsObject() {
		return ov
	}
	if m := strings.TrimSpace(item.Get("auto_reset_mode").Str); m == AutoModeOn || m == AutoModeOff {
		ov.AutoResetMode = m
	}
	if d := strings.TrimSpace(item.Get("auto_reset_threshold_dir").Str); d == persona.ThresholdDirGTE || d == persona.ThresholdDirLTE {
		ov.OverrideThresholdDir = d
	}
	if v := item.Get("auto_reset_days"); v.Exists() && v.Type == gjson.Number {
		f := v.Float()
		if !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 && f <= persona.MaxAutoResetDays {
			ov.OverrideDays = &f
		}
	}
	if m := strings.TrimSpace(item.Get("auto_credits_mode").Str); m == AutoModeOn || m == AutoModeOff {
		ov.AutoCreditsMode = m
	}
	return ov
}

func hasHubSettingsFields(data gjson.Result) bool {
	if !data.IsObject() {
		return false
	}
	return data.Get("session_pool_size").Exists() ||
		data.Get("configured_user_agent").Exists() ||
		data.Get("user_agent").Exists() ||
		data.Get("auto_reset_enabled").Exists()
}

func parseRemoteSettingsFromHubData(data gjson.Result) *persona.Settings {
	st := persona.DefaultSettings()
	if !data.IsObject() {
		return st
	}
	if cua := data.Get("configured_user_agent"); cua.Exists() {
		st.UserAgent = strings.TrimSpace(cua.String())
	} else if ua := data.Get("user_agent"); ua.Exists() {
		st.UserAgent = strings.TrimSpace(ua.String())
	}
	if co := data.Get("configured_originator"); co.Exists() {
		st.Originator = strings.TrimSpace(co.String())
	} else if orig := data.Get("originator"); orig.Exists() {
		st.Originator = strings.TrimSpace(orig.String())
	}
	applyPoolAndToggleSettingsFromJSON(st, data)
	applyAutomationSettingsFromJSON(st, data)
	return st
}

func applyPoolAndToggleSettingsFromJSON(st *persona.Settings, data gjson.Result) {
	if v := data.Get("session_pool_size"); v.Type == gjson.Number {
		st.SessionPoolSize = int(v.Int())
	}
	if v := data.Get("session_ttl_minutes"); v.Type == gjson.Number {
		st.SessionTTLMinutes = int(v.Int())
	}
	if v := data.Get("turn_pool_size"); v.Type == gjson.Number {
		st.TurnPoolSize = int(v.Int())
	}
	if v := data.Get("turn_ttl_minutes"); v.Type == gjson.Number {
		st.TurnTTLMinutes = int(v.Int())
	}
	if v := data.Get("native_websocket_enabled"); v.Exists() && v.Type != gjson.Null {
		ws := v.Bool()
		st.NativeWebSocketEnabled = &ws
	} else if v := data.Get("native_websocket"); v.Exists() && v.Type != gjson.Null {
		ws := v.Bool()
		st.NativeWebSocketEnabled = &ws
	}
	if v := data.Get("ws_max_connections"); v.Type == gjson.Number {
		st.WSMaxConnections = int(v.Int())
	}
	if v := data.Get("telemetry_enabled"); v.Exists() && v.Type != gjson.Null {
		st.TelemetryEnabled = v.Bool()
	}
	if v := data.Get("encrypted_rectify_enabled"); v.Exists() && v.Type != gjson.Null {
		st.EncryptedRectifyEnabled = v.Bool()
	}
}

func applyAutomationSettingsFromJSON(st *persona.Settings, data gjson.Result) {
	if v := data.Get("auto_reset_enabled"); v.Exists() && v.Type != gjson.Null {
		st.AutoResetEnabled = v.Bool()
	}
	if v := data.Get("auto_reset_threshold_dir"); v.Exists() {
		if strings.TrimSpace(v.String()) == persona.ThresholdDirLTE {
			st.AutoResetThresholdDir = persona.ThresholdDirLTE
		} else {
			st.AutoResetThresholdDir = persona.ThresholdDirGTE
		}
	}
	if v := data.Get("auto_reset_days"); v.Type == gjson.Number {
		st.AutoResetDays = v.Float()
	}
	if v := data.Get("auto_credits_enabled"); v.Exists() && v.Type != gjson.Null {
		st.AutoCreditsEnabled = v.Bool()
	}
}

func toHubRemoteSettingsView(st *persona.Settings) HubRemoteSettingsView {
	cur := st
	if cur == nil {
		cur = persona.DefaultSettings()
	}
	sSize, sTTL := cur.SessionPoolValues()
	tSize, tTTL := cur.TurnPoolValues()
	return HubRemoteSettingsView{
		UserAgent:               cur.UserAgent,
		Originator:              cur.Originator,
		SessionPoolSize:         sSize,
		SessionTTLMinutes:       sTTL,
		TurnPoolSize:            tSize,
		TurnTTLMinutes:          tTTL,
		NativeWebSocketEnabled:  cur.EffectiveNativeWebSocket(),
		WSMaxConnections:        cur.EffectiveWSMaxConnections(),
		TelemetryEnabled:        cur.EffectiveTelemetryEnabled(),
		EncryptedRectifyEnabled: cur.EffectiveEncryptedRectifyEnabled(),
		AutoResetEnabled:        cur.EffectiveAutoResetEnabled(),
		AutoResetThresholdDir:   cur.EffectiveAutoResetThresholdDir(),
		AutoResetDays:           cur.EffectiveAutoResetDays(),
		AutoCreditsEnabled:      cur.EffectiveAutoCreditsEnabled(),
	}
}

func formatHubWarning(r *pluginv1.ExecutionHTTPResponse, err error, secrets ...string) string {
	if err != nil {
		return RedactSecrets(status.Convert(err).Message(), secrets...)
	}
	if r == nil || r.GetStatus() == 0 {
		tErr := ""
		if r != nil {
			tErr = r.GetTransportError()
		}
		return "cannot reach Codex Hub / 无法连接 Codex Hub: " + snippetText(tErr, secrets...)
	}
	_, msg := extractHubError(r.GetBody())
	msg = RedactSecrets(msg, secrets...)
	if msg == "" {
		msg = snippetText(string(r.GetBody()), secrets...)
	}
	return fmt.Sprintf("Codex Hub returned HTTP %d / Codex Hub 返回 HTTP %d: %s", r.GetStatus(), r.GetStatus(), msg)
}

func (s *Service) listAllLocalAccountIDs(ctx context.Context, h pluginsdk.Host) ([]int64, bool) {
	var ids []int64
	cursor := ""
	for {
		list, next, err := h.ListAccounts(ctx, pluginsdk.AccountQuery{
			Cursor:          cursor,
			Limit:           200,
			IncludeInactive: true,
		})
		if err != nil {
			s.log().Debug("codex: list accounts for automation policies", "error", err.Error())
			return nil, false
		}
		for _, a := range list {
			if a.ID > 0 {
				ids = append(ids, a.ID)
			}
		}
		if next == "" || next == cursor {
			return ids, true
		}
		cursor = next
	}
}

func (s *Service) syncSummaryChunkPolicies(
	ctx context.Context,
	hubBase, hubKey string,
	chunk []subBatchTarget,
	exp time.Time,
	fresh map[int64]policyEntry,
) {
	reqPayload, hasKeys := buildSummariesQueryPayload(chunk, false)
	if !hasKeys {
		return
	}
	r, err := s.sendHubJSON(ctx, http.MethodPost, hubBase+HubAccountsSummariesPath, hubKey, reqPayload, true)
	if err != nil || r == nil || r.GetStatus() < 200 || r.GetStatus() > 299 {
		s.preservePreviousPolicies(chunk, exp, fresh)
		return
	}
	data := unwrapHubData(r.GetBody())
	byID := data.Get("by_id")
	byKey := data.Get("by_key")
	for _, t := range chunk {
		item := lookupSummaryItem(byID, byKey, t.remoteID, t.keyHash)
		if !item.IsObject() {
			continue
		}
		if itemID := item.Get("account_id").Int(); itemID > 0 {
			s.StoreHubBinding(ctx, t.localID, itemID, t.rawKey)
		}
		s.cacheSummaryExtras(ctx, t.localID, item)
		fresh[t.localID] = policyEntry{
			override:  parseSummaryAccountOverride(item),
			expiresAt: exp,
		}
	}
}

func (s *Service) preservePreviousPolicies(chunk []subBatchTarget, exp time.Time, fresh map[int64]policyEntry) {
	s.policyMu.RLock()
	defer s.policyMu.RUnlock()
	for _, t := range chunk {
		if prev, ok := s.policies[t.localID]; ok {
			fresh[t.localID] = policyEntry{override: prev.override, expiresAt: exp}
		}
	}
}
