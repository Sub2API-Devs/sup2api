package account

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const (
	// KVCreditsNamespace stores per-account cached Credits snapshots (accountCache: no expiry).
	KVCreditsNamespace = "credits"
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

type observedWindow struct {
	Key                string
	Utilization        float64
	UtilizationUnknown bool
	ResetsAtUnix       int64
	ObservedAtUnix     int64
}

type creditsMemoEntry struct {
	snap      CreditsSnapshot
	expiresAt time.Time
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

// StoreCredits caches account id's Credits snapshot in memory (5s L1 TTL) and KV.
func (s *Service) StoreCredits(ctx context.Context, id int64, snap CreditsSnapshot) {
	if s == nil || id <= 0 {
		return
	}
	now := s.now()
	if snap.UpdatedAt <= 0 {
		snap.UpdatedAt = now.Unix()
	}
	s.obsMu.Lock()
	s.creditsMemo[id] = creditsMemoEntry{snap: snap, expiresAt: now.Add(l1CacheTTL)}
	s.obsMu.Unlock()
	s.credits.Store(ctx, id, snap)
}

func (s *Service) loadAccountCredits(ctx context.Context, id int64) (CreditsSnapshot, bool) {
	if s == nil || id <= 0 {
		return CreditsSnapshot{}, false
	}
	now := s.now()
	s.obsMu.RLock()
	memo, ok := s.creditsMemo[id]
	s.obsMu.RUnlock()
	if ok && now.Before(memo.expiresAt) {
		return memo.snap, true
	}
	m, err := s.credits.LoadMany(ctx, []int64{id})
	if err != nil {
		return CreditsSnapshot{}, false
	}
	snap, found := m[accountKey(id)]
	if found {
		s.obsMu.Lock()
		if cur, exists := s.creditsMemo[id]; !exists || !now.Before(cur.expiresAt) {
			s.creditsMemo[id] = creditsMemoEntry{snap: snap, expiresAt: now.Add(l1CacheTTL)}
		}
		s.obsMu.Unlock()
	}
	return snap, found
}

// MarkCreditsExhausted records has_credits=false in memory and KV when an
// unshielded 429 usage_limit_reached proves no spendable Credits remain.
func (s *Service) MarkCreditsExhausted(ctx context.Context, id int64) {
	if s == nil || id <= 0 {
		return
	}
	s.StoreCredits(ctx, id, CreditsSnapshot{
		HasCredits: false,
		Unlimited:  false,
		UpdatedAt:  s.now().Unix(),
	})
}

func (s *Service) recordQuotaWindows(id int64, windows []*pluginv1.QuotaWindow, nowUnix int64) {
	if s == nil || id <= 0 {
		return
	}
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
	}
	s.observedWindows[id] = winMap
	s.obsMu.Unlock()
}

func (s *Service) clearObservedWindows(id int64) {
	if s == nil || id <= 0 {
		return
	}
	s.obsMu.Lock()
	delete(s.observedWindows, id)
	delete(s.shieldLogged, id)
	s.obsMu.Unlock()
}

func (s *Service) evictLocalCreditsAndWindows(id int64) {
	if s == nil || id <= 0 {
		return
	}
	s.obsMu.Lock()
	delete(s.observedWindows, id)
	delete(s.creditsMemo, id)
	delete(s.shieldLogged, id)
	s.obsMu.Unlock()
}

func usageStatusMessage(st int32, body []byte, secrets ...string) string {
	return fmt.Sprintf("usage endpoint status %d / 用量接口返回状态 %d: %s", st, st, snippetText(string(body), secrets...))
}

func quotaError(t pluginv1.QuotaResult_ErrorType, msg string) *pluginv1.QuotaResult {
	return &pluginv1.QuotaResult{ErrorType: t, ErrorMessage: textutil.Clip(msg, 500)}
}

func snippetText(raw string, secrets ...string) string {
	return textutil.Clip(strings.TrimSpace(RedactSecrets(raw, secrets...)), maxSnippetLen)
}
