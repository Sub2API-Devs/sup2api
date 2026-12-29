package account

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// issueReasons are the automatic disables a successful recovery probe lifts:
// the ones the account owner resolves on a Google page.
var issueReasons = []string{
	subhubclient.ReasonVerificationRequired,
	subhubclient.ReasonAccountBanned,
}

// credentialReasons are the automatic disables new or renewed credentials lift.
// A used-up quota is not one: it may be the same upstream account, and the quota
// refresh lifts it (ParseQuotaResponse).
var credentialReasons = []string{
	subhubclient.ReasonAccountBanned,
	subhubclient.ReasonVerificationRequired,
	subhubclient.ReasonAuthRejected,
	subhubclient.ReasonCredentialRejected,
}

// ProcessRawEvents synchronizes account creation, updates, and deletions with
// antigravity-hub in order. It returns the id of the last event done.
func (s *Service) ProcessRawEvents(ctx context.Context, events []*pluginv1.Event) (int64, error) {
	var acked int64
	for _, ev := range events {
		if err := s.passOnEvent(ctx, ev); err != nil {
			return acked, err
		}
		acked = max(acked, ev.GetId())
	}
	return acked, nil
}

func (s *Service) passOnEvent(ctx context.Context, ev *pluginv1.Event) error {
	e, ok := subhubclient.DecodeAccountEvent(hubcfg.HubIdentity, ev)
	if !ok {
		return nil
	}
	if err := s.syncer.HandleEvent(ctx, e); err != nil {
		return err
	}
	if e.Type != subhubclient.EventAccountUpdated || !e.Changed("credentials") {
		return nil
	}
	// New credentials may name another hub account, which knows neither the
	// name nor the proxy: give it both, as for a new account. The binding does
	// not tell whether it is another one: it is stored before the hub is
	// called, so a redelivered event would find it unchanged and skip the proxy.
	e.Type = subhubclient.EventAccountCreated
	return s.syncer.HandleEvent(ctx, e)
}

// afterAccountEvent refreshes what the plugin knows of an account after the
// event was passed on.
func (s *Service) afterAccountEvent(ctx context.Context, e subhubclient.AccountEvent) {
	switch {
	case e.Type == subhubclient.EventAccountDeleted:
		s.evictAccountCaches(ctx, e.AccountID)
		return
	case e.Type == subhubclient.EventAccountUpdated && !e.Changed("credentials"):
		return
	case e.Type == subhubclient.EventAccountUpdated:
		s.evictAccountCaches(ctx, e.AccountID)
		s.liftCredentialBlocks(ctx, e.AccountID)
	}
	h := s.host()
	if h == nil {
		return
	}
	acc, err := h.Account(ctx, e.AccountID)
	if err != nil {
		s.log().Warn("antigravity: read account after event", "account_id", e.AccountID, "error", err.Error())
		return
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	if sum := creds.Summary(); sum.known() {
		s.StoreSummary(ctx, e.AccountID, sum)
	}
}

func (s *Service) evictAccountCaches(ctx context.Context, id int64) {
	s.DeleteSummary(ctx, id)
	s.clearIssueAndCooldowns(ctx, id)
}

func (s *Service) clearIssueAndCooldowns(ctx context.Context, id int64) {
	if err := s.gate.ClearAccount(ctx, id); err != nil {
		s.log().Warn("antigravity: clear model cooldowns", "account_id", id, "error", err.Error())
	}
	if err := s.issues.DeleteIssue(ctx, id); err != nil {
		s.log().Warn("antigravity: delete account issue", "account_id", id, "error", err.Error())
	}
}

// liftCredentialBlocks puts an account back into use that was disabled for what
// its former credentials ran into.
func (s *Service) liftCredentialBlocks(ctx context.Context, id int64) {
	h := s.host()
	if h == nil {
		return
	}
	for _, prefix := range credentialReasons {
		_, err := pluginsdk.SetAccountAutomaticState(ctx, h, &pluginv1.SetAccountAutomaticStateRequest{
			AccountId: id,
			State: &pluginv1.AccountAutomaticState{
				Action:            pluginv1.AccountAutomaticState_ACTION_CLEAR,
				ClearReasonPrefix: prefix,
			},
		})
		if status.Code(err) == codes.Unimplemented {
			return
		}
		if err != nil {
			s.log().Warn("antigravity: clear automatic disable after credential update", "account_id", id, "error", err.Error())
			return
		}
	}
}
