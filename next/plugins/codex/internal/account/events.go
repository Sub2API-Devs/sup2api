package account

import (
	"context"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// OnEvents answers pluginsdk.EventHandler with how far ProcessRawEvents got.
func (s *Service) OnEvents(ctx context.Context, events []*pluginv1.Event) (*pluginv1.OnEventsResponse, error) {
	acked, err := s.ProcessRawEvents(ctx, events)
	return s.hub.EventsAnswer(ctx, acked, err)
}

// ProcessRawEvents passes the core's account events on to codex-hub in order, stopping at the
// first the hub could not take for now, and returns the id of the last one done. The automation
// policies are read again once per batch.
func (s *Service) ProcessRawEvents(ctx context.Context, events []*pluginv1.Event) (int64, error) {
	acked, err := s.hub.Syncer.ProcessEvents(ctx, events)
	needPolicySync, deleted := policyChanges(events, acked)
	if !needPolicySync {
		return acked, err
	}
	if err != nil {
		s.invalidatePolicySync()
		return acked, err
	}
	s.SyncAccountPolicies(ctx)
	// The core may still have listed an account that was just deleted.
	for _, id := range deleted {
		if err := s.hub.Bindings.Delete(ctx, id); err != nil {
			s.log().Warn("codex: delete hub_binding", "account_id", id, "error", err.Error())
		}
		s.evictDeletedAccountCaches(ctx, id)
	}
	return acked, nil
}

// policyChanges reports whether the events up to acked may have changed an account's automation
// policy, and which accounts they deleted.
func policyChanges(events []*pluginv1.Event, acked int64) (changed bool, deleted []int64) {
	for _, ev := range events {
		e, ok := subhubclient.DecodeAccountEvent(persona.HubIdentity, ev)
		if !ok || e.ID > acked {
			continue
		}
		switch e.Type {
		case subhubclient.EventAccountCreated:
			changed = true
		case subhubclient.EventAccountUpdated:
			changed = changed || e.Changed("credentials", "settings")
		case subhubclient.EventAccountDeleted:
			deleted = append(deleted, e.AccountID)
		}
	}
	return changed, deleted
}

// afterAccountEvent keeps the plugin's own caches consistent with an event passed on to the hub.
func (s *Service) afterAccountEvent(ctx context.Context, e subhubclient.AccountEvent) {
	switch {
	case e.Type == subhubclient.EventAccountDeleted:
		s.evictDeletedAccountCaches(ctx, e.AccountID)
		return
	case e.Type == subhubclient.EventAccountUpdated && !e.Changed("credentials"):
		return
	case e.Type == subhubclient.EventAccountUpdated:
		s.evictCredentialCaches(ctx, e.AccountID)
	}
	acc, err := s.host().Account(ctx, e.AccountID)
	if err != nil {
		s.log().Warn("codex: read the account of an event", "account_id", e.AccountID, "error", err.Error())
		return
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	s.StoreSubscription(ctx, e.AccountID, creds.Subscription())
}

// evictCredentialCaches forgets the plugin's own caches of the upstream account behind id.
func (s *Service) evictCredentialCaches(ctx context.Context, id int64) {
	s.DeleteSubscription(ctx, id)
	s.DeleteResetCount(ctx, id)
	s.logCacheError(KVCreditsNamespace, id, s.credits.Delete(ctx, id))
	s.clearObservedWindows(id)
}

func (s *Service) evictDeletedAccountCaches(ctx context.Context, id int64) {
	s.evictCredentialCaches(ctx, id)
	s.deleteEntry(ctx, KVAutoHistoryNamespace, accountKey(id))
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
}
