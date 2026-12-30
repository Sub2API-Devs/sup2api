package account

import (
	"context"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// issueReasons are the automatic disables a successful recovery probe lifts:
// the ones the account owner resolves on a Google page.
var issueReasons = []string{
	subhubclient.ReasonVerificationRequired,
	subhubclient.ReasonAccountBanned,
}

// OnEvents passes account creation, updates, and deletions on to
// antigravity-hub in order.
func (s *Service) OnEvents(ctx context.Context, events []*pluginv1.Event) (*pluginv1.OnEventsResponse, error) {
	return s.hub.OnEvents(ctx, events)
}

// afterAccountEvent refreshes what the plugin knows of an account after the
// event was passed on.
func (s *Service) afterAccountEvent(ctx context.Context, e subhubclient.AccountEvent) {
	switch {
	case e.Type == subhubclient.EventAccountDeleted:
		s.DeleteSummary(ctx, e.AccountID)
		return
	case e.Type == subhubclient.EventAccountUpdated && !e.Changed("credentials"):
		return
	case e.Type == subhubclient.EventAccountUpdated:
		s.DeleteSummary(ctx, e.AccountID)
	}
	acc, err := s.host().Account(ctx, e.AccountID)
	if err != nil {
		s.log().Warn("antigravity: read account after event", "account_id", e.AccountID, "error", err.Error())
		return
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	if sum := creds.Summary(); sum.known() {
		s.StoreSummary(ctx, e.AccountID, sum)
	}
}
