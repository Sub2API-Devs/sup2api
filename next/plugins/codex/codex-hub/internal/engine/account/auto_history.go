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

// AppendAutoHistory prepends entry to auto_history/<id> via CAS, keeping the 10 newest entries.
func (s *Service) AppendAutoHistory(ctx context.Context, id int64, entry AutoHistoryEntry) {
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
