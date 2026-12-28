package account

import (
	"context"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// Account lifecycle event types the core delivers to the plugin.
const (
	EventAccountCreated       = "account.created"
	EventAccountDeleted       = "account.deleted"
	EventAccountStatusChanged = "account.status_changed"
	EventAccountUpdated       = "account.updated"
)

// AccountEvent is one decoded core account event of a codex account.
type AccountEvent struct {
	ID        int64
	Type      string
	AccountID int64
	// Status is the new status of account.status_changed, lower-cased.
	Status string
	// ChangedFields are the fields an operator's edit changed, lower-cased.
	// The core's own token renewal sends account.updated without them.
	ChangedFields []string
}

// Changed reports whether field is among the event's changed fields.
func (e AccountEvent) Changed(field string) bool { return slices.Contains(e.ChangedFields, field) }

func decodeAccountEvent(ev *pluginv1.Event) (AccountEvent, bool) {
	payload := ev.GetPayloadJson()
	if pk := strings.TrimSpace(gjson.Get(payload, "plugin_key").String()); pk != "" && pk != "codex" {
		return AccountEvent{}, false
	}
	e := AccountEvent{
		ID:        ev.GetId(),
		Type:      ev.GetType(),
		AccountID: gjson.Get(payload, "account_id").Int(),
		Status:    strings.ToLower(strings.TrimSpace(gjson.Get(payload, "status").String())),
	}
	if e.AccountID <= 0 {
		return AccountEvent{}, false
	}
	if cf := gjson.Get(payload, "changed_fields"); cf.IsArray() {
		for _, f := range cf.Array() {
			e.ChangedFields = append(e.ChangedFields, strings.ToLower(strings.TrimSpace(f.String())))
		}
	}
	return e, true
}

// AccountEvents decodes events, keeping those with an account id that are
// not addressed to another plugin.
func AccountEvents(events []*pluginv1.Event) []AccountEvent {
	out := make([]AccountEvent, 0, len(events))
	for _, ev := range events {
		if e, ok := decodeAccountEvent(ev); ok {
			out = append(out, e)
		}
	}
	return out
}

// ProcessRawEvents processes raw core outbox events sequentially, stopping at the first retryable
// remote synchronization error and returning the last consecutively succeeded event ID.
func (s *Service) ProcessRawEvents(ctx context.Context, events []*pluginv1.Event) (int64, error) {
	var acked int64
	needPolicySync := false
	var deletedIDs []int64

	for _, rawEv := range events {
		e, ok := decodeAccountEvent(rawEv)
		if !ok {
			acked = max(acked, rawEv.GetId())
			continue
		}
		if err := s.applySingleAccountEvent(ctx, e, &needPolicySync, &deletedIDs); err != nil {
			if needPolicySync {
				s.invalidatePolicySync()
			}
			return acked, err
		}
		acked = max(acked, rawEv.GetId())
	}
	s.finishEventBatchPolicySync(ctx, needPolicySync, deletedIDs)
	return acked, nil
}

// HandleAccountEvents synchronizes host-owned account creation, delta metadata (name, status, proxy),
// status transitions, and deletion with codex-hub while keeping local KV and L1 caches consistent.
func (s *Service) HandleAccountEvents(ctx context.Context, events []AccountEvent) {
	needPolicySync := false
	var deletedIDs []int64
	for _, e := range events {
		_ = s.applySingleAccountEvent(ctx, e, &needPolicySync, &deletedIDs)
	}
	s.finishEventBatchPolicySync(ctx, needPolicySync, deletedIDs)
}

func (s *Service) applySingleAccountEvent(
	ctx context.Context,
	e AccountEvent,
	needPolicySync *bool,
	deletedIDs *[]int64,
) error {
	switch e.Type {
	case EventAccountCreated:
		if err := s.syncAccountOnEvent(ctx, e); err != nil {
			return err
		}
		*needPolicySync = true
	case EventAccountUpdated:
		if e.Changed("credentials") {
			s.DeleteSubscription(ctx, e.AccountID)
			s.DeleteResetCount(ctx, e.AccountID)
			s.credits.Delete(ctx, e.AccountID)
			s.evictLocalCreditsAndWindows(e.AccountID)
			*needPolicySync = true
		}
		if e.Changed("settings") {
			*needPolicySync = true
		}
		return s.syncAccountOnEvent(ctx, e)
	case EventAccountStatusChanged:
		return s.syncAccountStatusToHub(ctx, e.AccountID, e.Status)
	case EventAccountDeleted:
		if err := s.deleteAccountFromHub(ctx, e.AccountID); err != nil {
			return err
		}
		*deletedIDs = append(*deletedIDs, e.AccountID)
		s.evictDeletedAccountCaches(ctx, e.AccountID)
	}
	return nil
}

func (s *Service) finishEventBatchPolicySync(ctx context.Context, needPolicySync bool, deletedIDs []int64) {
	if !needPolicySync {
		return
	}
	s.SyncAccountPolicies(ctx)
	for _, id := range deletedIDs {
		s.deleteEntry(ctx, KVHubBindingNamespace, accountKey(id))
		s.evictDeletedAccountCaches(ctx, id)
	}
}

func (s *Service) evictDeletedAccountCaches(ctx context.Context, id int64) {
	k := accountKey(id)
	s.DeleteSubscription(ctx, id)
	s.DeleteResetCount(ctx, id)
	s.credits.Delete(ctx, id)
	s.deleteEntry(ctx, KVAutoHistoryNamespace, k)
	s.purgeLocalAccountState(id)
}

func (s *Service) purgeLocalAccountState(id int64) {
	if s == nil || id <= 0 {
		return
	}
	s.policyMu.Lock()
	delete(s.policies, id)
	s.policyMu.Unlock()

	s.shieldMu.Lock()
	delete(s.autoResetRefreshAt, id)
	s.shieldMu.Unlock()

	s.evictLocalCreditsAndWindows(id)
}
