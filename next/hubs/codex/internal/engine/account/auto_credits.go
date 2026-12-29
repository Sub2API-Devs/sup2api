package account

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"math"
	"strconv"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const (
	// KVCreditsNamespace stores per-account cached Credits snapshots (accountCache: no expiry).
	KVCreditsNamespace = "credits"

	creditsWriteThrottleSec = 15
)

// CreditsSnapshot holds one account's cached OpenAI Credits balance metadata.
type CreditsSnapshot struct {
	HasCredits bool   `json:"has_credits"`
	Unlimited  bool   `json:"unlimited"`
	Balance    string `json:"balance,omitempty"`
	UpdatedAt  int64  `json:"updated_at"`
}

// Usable reports whether the snapshot reflects spendable Credits.
func (c CreditsSnapshot) Usable() bool {
	if c.Unlimited {
		return true
	}
	if !c.HasCredits {
		return false
	}
	return c.Balance == "" || parseBalancePositive(c.Balance)
}

// ObservedRateLimits carries rate-limit and Credits observations from wire_tap / WS events.
type ObservedRateLimits struct {
	PrimaryUsedPercent     *float64
	PrimaryWindowMinutes   *int64
	PrimaryResetAt         *int64
	SecondaryUsedPercent   *float64
	SecondaryWindowMinutes *int64
	SecondaryResetAt       *int64
	CreditsHasCredits      *bool
	CreditsUnlimited       *bool
	CreditsBalance         *string
	ReachedType            *string
}

type observedWindow struct {
	Key                string
	Utilization        float64
	UtilizationUnknown bool
	ResetsAtUnix       int64
	ObservedAtUnix     int64
}

type creditsMemoEntry struct {
	snap       CreditsSnapshot
	lastSyncAt int64
}

type usageCreditsWire struct {
	HasCredits *bool           `json:"has_credits"`
	Unlimited  *bool           `json:"unlimited"`
	Balance    json.RawMessage `json:"balance"`
}

func (w *usageCreditsWire) snapshot(nowUnix int64) *CreditsSnapshot {
	if w == nil {
		return nil
	}
	snap := &CreditsSnapshot{
		Balance:   parseFlexibleBalance(w.Balance),
		UpdatedAt: nowUnix,
	}
	if w.HasCredits != nil {
		snap.HasCredits = *w.HasCredits
	}
	if w.Unlimited != nil {
		snap.Unlimited = *w.Unlimited
	}
	return snap
}

func parseFlexibleBalance(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	var num json.Number
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if dec.Decode(&num) != nil {
		return ""
	}
	f, err := num.Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return ""
	}
	return num.String()
}

func parseBalancePositive(bal string) bool {
	trimmed := strings.TrimSpace(bal)
	if trimmed == "" {
		return false
	}
	v, err := strconv.ParseFloat(trimmed, 64)
	return err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
}

// StoreCredits caches account id's Credits snapshot in memory and KV.
func (s *Service) StoreCredits(ctx context.Context, id int64, snap CreditsSnapshot) {
	if s == nil || id <= 0 {
		return
	}
	if snap.UpdatedAt <= 0 {
		snap.UpdatedAt = s.now().Unix()
	}
	s.obsMu.Lock()
	s.creditsMemo[id] = creditsMemoEntry{snap: snap, lastSyncAt: snap.UpdatedAt}
	s.obsMu.Unlock()
	s.credits.Store(ctx, id, snap)
}

func (s *Service) loadAccountCredits(ctx context.Context, id int64) (CreditsSnapshot, bool) {
	if s == nil || id <= 0 {
		return CreditsSnapshot{}, false
	}
	s.obsMu.RLock()
	memo, ok := s.creditsMemo[id]
	s.obsMu.RUnlock()
	if ok {
		return memo.snap, true
	}
	m, err := s.credits.LoadMany(ctx, []int64{id})
	if err != nil {
		return CreditsSnapshot{}, false
	}
	snap, found := m[accountKey(id)]
	if found {
		s.obsMu.Lock()
		if _, exists := s.creditsMemo[id]; !exists {
			s.creditsMemo[id] = creditsMemoEntry{snap: snap, lastSyncAt: snap.UpdatedAt}
		}
		s.obsMu.Unlock()
	}
	return snap, found
}

// ObserveRateLimits ingests passive rate-limit and Credits observations from
// sub2api-codex-cli stdout without blocking the bridge reader goroutine.
func (s *Service) ObserveRateLimits(id int64, rl ObservedRateLimits) {
	if s == nil || id <= 0 {
		return
	}
	nowUnix := s.now().Unix()
	var reset7dUnix int64
	var full7d, recovered7d bool

	s.obsMu.Lock()
	winMap := s.observedWindows[id]
	if winMap == nil {
		winMap = make(map[string]observedWindow, 2)
		s.observedWindows[id] = winMap
	}
	applySlot := func(mins *int64, used *float64, resetAt *int64) {
		if mins == nil || used == nil || math.IsNaN(*used) || math.IsInf(*used, 0) || *used < 0 {
			return
		}
		key := manifest.QuotaWindowKey(strconv.FormatInt(*mins, 10))
		if key == "" {
			return
		}
		var rUnix int64
		if resetAt != nil && *resetAt > 0 {
			rUnix = *resetAt
			if rUnix > 1e11 {
				rUnix /= 1000
			}
		} else if prev, ok := winMap[key]; ok && prev.ResetsAtUnix > nowUnix {
			rUnix = prev.ResetsAtUnix
		}
		winMap[key] = observedWindow{
			Key:            key,
			Utilization:    *used,
			ResetsAtUnix:   rUnix,
			ObservedAtUnix: nowUnix,
		}
		if key == "7d" {
			if *used >= 100 && rUnix > nowUnix {
				full7d = true
				reset7dUnix = rUnix
			} else if *used < 100 {
				recovered7d = true
			}
		}
	}
	applySlot(rl.PrimaryWindowMinutes, rl.PrimaryUsedPercent, rl.PrimaryResetAt)
	applySlot(rl.SecondaryWindowMinutes, rl.SecondaryUsedPercent, rl.SecondaryResetAt)

	var syncSnap *CreditsSnapshot
	if rl.CreditsHasCredits != nil || rl.CreditsUnlimited != nil || rl.CreditsBalance != nil {
		prev, hadPrev := s.creditsMemo[id]
		next := prev.snap
		next.UpdatedAt = nowUnix
		if rl.CreditsHasCredits != nil {
			next.HasCredits = *rl.CreditsHasCredits
		}
		if rl.CreditsUnlimited != nil {
			next.Unlimited = *rl.CreditsUnlimited
		}
		if rl.CreditsBalance != nil {
			next.Balance = strings.TrimSpace(*rl.CreditsBalance)
		}
		changed := !hadPrev ||
			next.HasCredits != prev.snap.HasCredits ||
			next.Unlimited != prev.snap.Unlimited ||
			next.Balance != prev.snap.Balance
		lastSync := prev.lastSyncAt
		if changed || nowUnix-lastSync >= creditsWriteThrottleSec {
			lastSync = nowUnix
			cp := next
			syncSnap = &cp
		}
		s.creditsMemo[id] = creditsMemoEntry{snap: next, lastSyncAt: lastSync}
	}
	s.obsMu.Unlock()

	if syncSnap != nil {
		snap := *syncSnap
		s.goBackground(func(bctx context.Context) {
			s.credits.Store(bctx, id, snap)
		})
	}
	if recovered7d {
		s.maybeMarkQuotaRecoveredAsync(id, nowUnix)
	}
	if full7d {
		s.TriggerAutoResetAsync(id, reset7dUnix)
	}
}

func (s *Service) recordQuotaWindowsAndMaybeReset(ctx context.Context, id int64, windows []*pluginv1.QuotaWindow, nowUnix int64) {
	if s == nil || id <= 0 {
		return
	}
	var full7d, recovered7d bool
	var reset7dUnix int64
	s.obsMu.Lock()
	winMap := make(map[string]observedWindow, len(windows))
	for _, w := range windows {
		if w == nil || w.GetKey() == "" {
			continue
		}
		winMap[w.GetKey()] = observedWindow{
			Key:                w.GetKey(),
			Utilization:        w.GetUtilization(),
			UtilizationUnknown: w.GetUtilizationUnknown(),
			ResetsAtUnix:       w.GetResetsAtUnix(),
			ObservedAtUnix:     nowUnix,
		}
		if w.GetKey() == "7d" && !w.GetUtilizationUnknown() {
			if w.GetUtilization() >= 100 && w.GetResetsAtUnix() > nowUnix {
				full7d = true
				reset7dUnix = w.GetResetsAtUnix()
			} else if w.GetUtilization() < 100 {
				recovered7d = true
			}
		}
	}
	s.observedWindows[id] = winMap
	s.obsMu.Unlock()

	if recovered7d {
		s.markAutoResetQuotaRecovered(ctx, id)
	}
	if full7d {
		s.MaybeTriggerAutoReset(ctx, id, reset7dUnix)
	}
}

func (s *Service) clearObservedWindows(id int64) {
	if s == nil || id <= 0 {
		return
	}
	s.obsMu.Lock()
	delete(s.observedWindows, id)
	s.obsMu.Unlock()
}

func usageStatusMessage(st int32, body []byte, secrets ...string) string {
	return fmt.Sprintf("usage endpoint status %d / 用量接口返回状态 %d: %s", st, st, snippetText(string(body), secrets...))
}

func quotaError(t pluginv1.QuotaResult_ErrorType, msg string) *pluginv1.QuotaResult {
	return &pluginv1.QuotaResult{ErrorType: t, ErrorMessage: textutil.Clip(msg, 500)}
}

func snippetText(raw string, secrets ...string) string {
	return textutil.Clip(strings.TrimSpace(hubcore.RedactSecrets(raw, secrets...)), maxSnippetLen)
}
