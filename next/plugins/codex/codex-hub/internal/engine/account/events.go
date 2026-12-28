package account

import (
	"context"
	"slices"
)

// Account lifecycle event types.
const (
	EventAccountDeleted       = "account.deleted"
	EventAccountStatusChanged = "account.status_changed"
	EventAccountUpdated       = "account.updated"
)

// AccountEvent is one decoded account lifecycle event of a codex account.
type AccountEvent struct {
	Type          string
	AccountID     int64
	Status        string
	ChangedFields []string
}

// Changed reports whether field is among the event's changed fields.
func (e AccountEvent) Changed(field string) bool { return slices.Contains(e.ChangedFields, field) }

// HandleAccountEvents evicts per-account KV and in-memory state when an account
// is deleted or its credentials change, and refreshes in-memory automation
// policies when account settings change.
func (s *Service) HandleAccountEvents(ctx context.Context, events []AccountEvent) {
	needPolicySync := false
	for _, e := range events {
		switch e.Type {
		case EventAccountDeleted:
			k := accountKey(e.AccountID)
			s.subs.Delete(ctx, e.AccountID)
			s.resets.Delete(ctx, e.AccountID)
			s.credits.Delete(ctx, e.AccountID)
			s.deleteEntry(ctx, KVAutoResetNamespace, k)
			s.deleteEntry(ctx, KVAutoHistoryNamespace, k)
			s.purgeLocalAccountState(e.AccountID)
			s.publishAutoResetBroadcast(ctx, e.AccountID)
		case EventAccountUpdated:
			if e.Changed("credentials") {
				s.subs.Delete(ctx, e.AccountID)
				s.resets.Delete(ctx, e.AccountID)
				s.credits.Delete(ctx, e.AccountID)
			}
			if len(e.ChangedFields) == 0 || e.Changed("settings") {
				needPolicySync = true
			}
		}
	}
	if needPolicySync {
		s.SyncAccountPolicies(ctx)
	}
}

func (s *Service) purgeLocalAccountState(id int64) {
	if s == nil || id <= 0 {
		return
	}
	s.policyMu.Lock()
	delete(s.policies, id)
	s.policyMu.Unlock()

	s.obsMu.Lock()
	delete(s.observedWindows, id)
	delete(s.creditsMemo, id)
	s.obsMu.Unlock()

	s.resetMu.Lock()
	delete(s.resetCache, id)
	s.resetMu.Unlock()
}
