package usage

import (
	"context"
	"encoding/json"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// Keys of usage_logs.anomalies whose JSON names accounts.
const anomalyFailurePolicy = "failure_policy"

// shapeAnomalies prepares the traces in a record's anomalies for an
// operator (CONTRACTS §15.2): without account:read every account id goes
// (the availability samples stay, without their account, and so do the
// failure policy events); with it the availability samples get the
// account names, read in one query. A trace that cannot be parsed is
// dropped for a caller without account:read rather than shown unredacted.
func (s *Service) shapeAnomalies(ctx context.Context, raw json.RawMessage, accounts bool) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		if accounts {
			return raw
		}
		return nil
	}
	changed := false
	if v, ok := m[core.AnomalyAvailability]; ok {
		out, keep := s.shapeAvailability(ctx, v, accounts)
		if keep {
			m[core.AnomalyAvailability] = out
		} else {
			delete(m, core.AnomalyAvailability)
		}
		changed = true
	}
	if v, ok := m[core.AnomalyScheduling]; ok {
		out, keep := s.shapeScheduling(ctx, v, accounts)
		if keep {
			m[core.AnomalyScheduling] = out
		} else {
			delete(m, core.AnomalyScheduling)
		}
		changed = true
	}
	if _, ok := m[core.AnomalyAttempts]; ok {
		// The detail serves it as attempt_trail, shaped there.
		delete(m, core.AnomalyAttempts)
		changed = true
	}
	if v, ok := m[anomalyFailurePolicy]; ok && !accounts {
		if out, ok := redactFailurePolicy(v); ok {
			m[anomalyFailurePolicy] = out
		} else {
			delete(m, anomalyFailurePolicy)
		}
		changed = true
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return out
}

// decodeTrace reads an anomalies value: a JSON string holding JSON.
func decodeTrace(v json.RawMessage, into any) bool {
	var s string
	return json.Unmarshal(v, &s) == nil && json.Unmarshal([]byte(s), into) == nil
}

func encodeTrace(v any) (json.RawMessage, bool) {
	inner, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	out, err := json.Marshal(string(inner))
	return out, err == nil
}

// shapeScheduling is shapeAvailability for the scheduling trace: without
// account:read the skips stay, without their account.
func (s *Service) shapeScheduling(ctx context.Context, v json.RawMessage, accounts bool) (json.RawMessage, bool) {
	var tr core.SchedulingTrace
	if !decodeTrace(v, &tr) {
		return v, accounts
	}
	if !accounts {
		for i := range tr.Skipped {
			tr.Skipped[i].AccountID, tr.Skipped[i].AccountName = 0, ""
		}
		return encodeTrace(&tr)
	}
	ids := make([]int64, 0, len(tr.Skipped))
	for _, skip := range tr.Skipped {
		if skip.AccountID > 0 {
			ids = append(ids, skip.AccountID)
		}
	}
	names, ok := s.accountNames(ctx, ids)
	if !ok {
		return v, true // the ids still say which accounts
	}
	for i := range tr.Skipped {
		tr.Skipped[i].AccountName = names[tr.Skipped[i].AccountID]
	}
	out, ok := encodeTrace(&tr)
	if !ok {
		return v, true
	}
	return out, true
}

// nameTrail gives each step of tr its account's name: one query for the
// record a detail opens, where a list would need one per page and shows the
// ids alone. Names that cannot be read are left out; the ids still say
// which accounts.
func (s *Service) nameTrail(ctx context.Context, tr *core.AttemptTrail) {
	ids := make([]int64, 0, len(tr.Steps))
	for _, st := range tr.Steps {
		ids = append(ids, st.AccountID)
	}
	names, _ := s.accountNames(ctx, ids)
	for i := range tr.Steps {
		tr.Steps[i].AccountName = names[tr.Steps[i].AccountID]
	}
}

// accountNames reads the names of the accounts (deleted ones included, as a
// trace outlives its accounts); false when they could not be read.
func (s *Service) accountNames(ctx context.Context, ids []int64) (map[int64]string, bool) {
	names := map[int64]string{}
	if len(ids) == 0 {
		return names, true
	}
	rows, err := store.G(ctx, s.db.Gorm).Model(&model.Account{}).Select("id, name").Where("id = ANY(?)", store.Int64s(ids)).Rows()
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if rows.Scan(&id, &name) == nil {
			names[id] = name
		}
	}
	return names, rows.Err() == nil
}

func (s *Service) shapeAvailability(ctx context.Context, v json.RawMessage, accounts bool) (json.RawMessage, bool) {
	var tr core.AvailabilityTrace
	if !decodeTrace(v, &tr) {
		return v, accounts
	}
	lists := [][]core.AvailabilitySample{tr.Samples, tr.Guard}
	if !accounts {
		for _, list := range lists {
			for i := range list {
				list[i].AccountID, list[i].AccountName = 0, ""
			}
		}
		return encodeTrace(&tr)
	}
	var ids []int64
	for _, list := range lists {
		for _, sample := range list {
			if sample.AccountID > 0 {
				ids = append(ids, sample.AccountID)
			}
		}
	}
	if len(ids) == 0 {
		return v, true
	}
	names, ok := s.accountNames(ctx, ids)
	if !ok {
		return v, true // the ids still say which accounts
	}
	for _, list := range lists {
		for i := range list {
			list[i].AccountName = names[list[i].AccountID]
		}
	}
	out, ok := encodeTrace(&tr)
	if !ok {
		return v, true
	}
	return out, true
}

// redactFailurePolicy removes account_id from every failure policy event,
// keeping every other field as recorded.
func redactFailurePolicy(v json.RawMessage) (json.RawMessage, bool) {
	var events []map[string]json.RawMessage
	if !decodeTrace(v, &events) {
		return nil, false
	}
	for _, e := range events {
		delete(e, "account_id")
	}
	return encodeTrace(events)
}
