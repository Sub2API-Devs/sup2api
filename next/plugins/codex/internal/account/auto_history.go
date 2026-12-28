package account

import (
	"context"
	"encoding/json"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// KVAutoHistoryNamespace stores per-account newest-first automation history entries (capped at 10).
	KVAutoHistoryNamespace = "auto_history"

	maxAutoHistoryEntries = 10
	resetCycleJitterSec   = 240

	HistoryKindResetOK         = "reset_ok"
	HistoryKindResetNoCredit   = "reset_no_credit"
	HistoryKindResetNothing    = "reset_nothing"
	HistoryKindResetFailed     = "reset_failed"
	HistoryKindCreditsShielded = "credits_shielded"
	HistoryKindCreditsActive   = "credits_active"
)

// AutoHistoryEntry records one automatic reset or Credits shield transition.
type AutoHistoryEntry struct {
	TS             int64   `json:"ts"`
	Kind           string  `json:"kind"`
	Outcome        string  `json:"outcome,omitempty"`
	WindowsReset   int     `json:"windows_reset,omitempty"`
	CycleResetAt   int64   `json:"cycle_reset_at,omitempty"`
	RemainingDays  float64 `json:"remaining_days,omitempty"`
	CreditsBalance string  `json:"credits_balance,omitempty"`
	Detail         string  `json:"detail,omitempty"`
}

type shieldLogMemo struct {
	kind         string
	cycleResetAt int64
}

// AppendAutoHistory prepends entry to auto_history/<id> via CAS, keeping the 10 newest entries.
func (s *Service) AppendAutoHistory(ctx context.Context, id int64, entry AutoHistoryEntry) {
	s.appendAutoHistoryCond(ctx, id, entry, false)
}

func (s *Service) appendAutoHistoryCond(ctx context.Context, id int64, entry AutoHistoryEntry, dedupeCreditsCycle bool) {
	if s == nil || id <= 0 {
		return
	}
	kv, err := s.kv()
	if err != nil {
		return
	}
	if entry.TS <= 0 {
		entry.TS = s.now().Unix()
	}
	key := accountKey(id)
	for range 3 {
		raw, found, err := kv.Get(ctx, KVAutoHistoryNamespace, key)
		if err != nil {
			s.log().Warn("codex: read auto_history", "account_id", id, "error", err.Error())
			return
		}
		var list []AutoHistoryEntry
		if found && len(raw) > 0 {
			_ = json.Unmarshal(raw, &list)
		}
		if dedupeCreditsCycle && hasMatchingRecentCreditsEvent(list, entry.Kind, entry.CycleResetAt) {
			return
		}
		next := make([]AutoHistoryEntry, 0, min(len(list)+1, maxAutoHistoryEntries))
		next = append(next, entry)
		for _, prev := range list {
			if len(next) >= maxAutoHistoryEntries {
				break
			}
			next = append(next, prev)
		}
		b, _ := json.Marshal(next)
		r, err := pluginsdk.KVCompareAndSwap(ctx, kv, KVAutoHistoryNamespace, key, pluginsdk.KVCASRequest{
			ExpectFound: found,
			Expect:      raw,
			Value:       b,
		})
		if err != nil {
			s.log().Warn("codex: write auto_history", "account_id", id, "error", err.Error())
			return
		}
		if r.Swapped {
			return
		}
	}
}

func sameResetCycle(a, b int64) bool {
	if a <= 0 || b <= 0 {
		return false
	}
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= resetCycleJitterSec
}

func hasMatchingRecentCreditsEvent(list []AutoHistoryEntry, kind string, cycleResetAt int64) bool {
	for _, e := range list {
		if e.Kind != HistoryKindCreditsShielded && e.Kind != HistoryKindCreditsActive {
			continue
		}
		return e.Kind == kind && sameResetCycle(e.CycleResetAt, cycleResetAt)
	}
	return false
}

func (s *Service) recordCreditsModeEventAsync(id int64, kind string, cycleResetUnix, nowUnix int64) {
	if s == nil || id <= 0 || cycleResetUnix <= 0 {
		return
	}
	s.obsMu.Lock()
	if prev, ok := s.shieldLogged[id]; ok && prev.kind == kind && sameResetCycle(prev.cycleResetAt, cycleResetUnix) {
		s.obsMu.Unlock()
		return
	}
	s.shieldLogged[id] = shieldLogMemo{kind: kind, cycleResetAt: cycleResetUnix}
	bal := ""
	if memo, ok := s.creditsMemo[id]; ok {
		bal = memo.snap.Balance
	}
	s.obsMu.Unlock()

	entry := AutoHistoryEntry{
		TS:             nowUnix,
		Kind:           kind,
		CycleResetAt:   cycleResetUnix,
		CreditsBalance: bal,
	}
	s.goBackground(func(bctx context.Context) {
		s.appendAutoHistoryCond(bctx, id, entry, true)
	})
}

// LoadAutoHistories reads per-account automation histories in a single batch KVGetMany call.
func (s *Service) LoadAutoHistories(ctx context.Context, ids []int64) (map[string][]AutoHistoryEntry, error) {
	out := make(map[string][]AutoHistoryEntry, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	kv, err := s.kv()
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = accountKey(id)
	}
	values, err := pluginsdk.KVGetMany(ctx, kv, KVAutoHistoryNamespace, keys)
	if err != nil {
		s.log().Warn("codex: read auto_history batch", "accounts", len(ids), "error", err.Error())
		return nil, err
	}
	for i, v := range values {
		if !v.Found || len(v.Value) == 0 {
			continue
		}
		var list []AutoHistoryEntry
		if err := json.Unmarshal(v.Value, &list); err != nil {
			s.log().Warn("codex: decode auto_history", "account_id", ids[i], "error", err.Error())
			continue
		}
		if len(list) > maxAutoHistoryEntries {
			list = list[:maxAutoHistoryEntries]
		}
		if len(list) > 0 {
			out[keys[i]] = list
		}
	}
	return out, nil
}
