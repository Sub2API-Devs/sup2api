package grokbuild

import (
	"context"
	"errors"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// legacyQuotaReason starts the reason releases before 0.4.0 gave an account
// that had used up its credits.
const legacyQuotaReason = "Grok usage limit reached"

// OnEvents implements pluginsdk.EventHandler: what the core owns of an
// account goes to grok-hub in the order it changed.
func (p *Plugin) OnEvents(ctx context.Context, in *pluginv1.OnEventsRequest) (*pluginv1.OnEventsResponse, error) {
	var acked int64
	for _, ev := range in.GetEvents() {
		if err := p.passOn(ctx, ev); err != nil {
			msg := subhubclient.RedactSecrets(err.Error(), p.saved().HubAPIKey)
			if acked == 0 {
				return nil, errors.New(msg)
			}
			// An error would lose acked: the core delivers the rest again.
			p.log().WarnContext(ctx, "grok: an account event waits for Grok Hub", "event_id", ev.GetId(), "error", msg)
			break
		}
		acked = max(acked, ev.GetId())
	}
	return &pluginv1.OnEventsResponse{AckedThroughId: acked}, nil
}

func (p *Plugin) passOn(ctx context.Context, ev *pluginv1.Event) error {
	e, ok := subhubclient.DecodeAccountEvent(HubIdentity, ev)
	if !ok {
		return nil
	}
	if err := p.syncer.HandleEvent(ctx, e); err != nil {
		return err
	}
	if e.Type != subhubclient.EventAccountUpdated || !e.Changed("credentials") {
		return nil
	}
	// New credentials may name another account of the hub, or one that saving
	// the form imported without knowing its name and proxy: give it both, as
	// for a new account.
	e.Type = subhubclient.EventAccountCreated
	return p.syncer.HandleEvent(ctx, e)
}

// afterAccountEvent forgets what was known of the upstream account when an
// account got new credentials or was deleted.
func (p *Plugin) afterAccountEvent(ctx context.Context, e subhubclient.AccountEvent) {
	deleted := e.Type == subhubclient.EventAccountDeleted
	if !deleted && (e.Type != subhubclient.EventAccountUpdated || !e.Changed("credentials")) {
		return
	}
	if err := p.gate.ClearAccount(ctx, e.AccountID); err != nil {
		p.log().WarnContext(ctx, "grok: clear the model cooldowns", "account_id", e.AccountID, "error", err.Error())
	}
	if err := p.issues.DeleteIssue(ctx, e.AccountID); err != nil {
		p.log().WarnContext(ctx, "grok: clear the account issue", "account_id", e.AccountID, "error", err.Error())
	}
	if !deleted {
		p.liftCredentialBlocks(ctx, e.AccountID)
	}
}

// liftCredentialBlocks puts an account back into use that was disabled for
// what its former credentials ran into. Used-up credits stay a reason: it may
// be the same upstream account. Those of an earlier release do not: grok-hub
// reports them anew.
func (p *Plugin) liftCredentialBlocks(ctx context.Context, id int64) {
	acc, err := p.host().Account(ctx, id)
	if err != nil || acc.GetProperties().GetStatus() != "auto_disabled" {
		return
	}
	for _, reason := range []string{
		subhubclient.ReasonAuthRejected, subhubclient.ReasonCredentialRejected,
		subhubclient.ReasonAccountBanned, subhubclient.ReasonVerificationRequired, legacyQuotaReason,
	} {
		_, err := pluginsdk.SetAccountAutomaticState(ctx, p.host(), &pluginv1.SetAccountAutomaticStateRequest{
			AccountId: id,
			State:     &pluginv1.AccountAutomaticState{Action: pluginv1.AccountAutomaticState_ACTION_CLEAR, ClearReasonPrefix: reason},
		})
		if err != nil {
			p.log().WarnContext(ctx, "grok: enable the account after new credentials", "account_id", id, "error", err.Error())
			return
		}
	}
}
