package account

import (
	"cmp"
	"context"
	"strings"

	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// refreshReauthorizedAccount applies a successful OAuth exchange or token
// import to saved account localID, but only when the hub re-authorized the very
// account its stored credentials are bound to. The key does not change then, so
// saving the form raises no credentials event and nothing else would lift the
// automatic disable.
//
// Any other result belongs to a form nobody has saved yet: hub_binding, the
// summary, the issue and the account's state must stay as they are, or deleting
// the account later would delete the wrong hub account. OnEvents handles it once
// the account is saved.
func (s *Service) refreshReauthorizedAccount(ctx context.Context, localID int64, key string, view RemoteAccountView) {
	if localID <= 0 || !s.boundToRemote(ctx, localID, key, view.RemoteAccountID) {
		return
	}
	nowUnix := s.now().Unix()
	sum := summaryFromRemoteView(view, nowUnix)
	if sum.known() {
		s.StoreSummary(ctx, localID, sum)
	} else {
		s.DeleteSummary(ctx, localID)
	}
	if issue, ok := issueFromRemoteSummary(sum, nowUnix); ok {
		if err := s.hub.Issues.SaveUpstreamIssue(ctx, localID, issue); err != nil {
			s.log().Warn("antigravity: save account issue", "account_id", localID, "error", err.Error())
		}
		return
	}
	if !remoteViewHealthy(view) {
		return
	}
	s.hub.ForgetUpstream(ctx, localID)
	s.hub.LiftCredentialBlocks(ctx, localID)
}

func remoteViewHealthy(view RemoteAccountView) bool {
	return strings.EqualFold(strings.TrimSpace(view.Status), "active") &&
		strings.TrimSpace(view.VerifyURL) == "" &&
		strings.TrimSpace(view.BanCode) == ""
}

// boundToRemote reports whether the stored credentials of localID name the hub
// account that key and remoteID belong to. Two known keys decide alone: an equal
// id under another key is an account of another hub, or one whose key was
// replaced, and saving the new key raises the credentials event anyway.
func (s *Service) boundToRemote(ctx context.Context, localID int64, key string, remoteID int64) bool {
	h := s.host()
	if h == nil {
		return false
	}
	acc, err := h.Account(ctx, localID)
	if err != nil {
		s.log().Warn("antigravity: read account after re-authorization", "account_id", localID, "error", err.Error())
		return false
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	storedKey, newKey := subhubclient.CleanSecret(creds.AccountAPIKey), subhubclient.CleanSecret(key)
	if storedKey != "" && newKey != "" {
		return storedKey == newKey
	}
	bind, _ := s.LoadHubBinding(ctx, localID)
	storedID := cmp.Or(creds.RemoteAccountID, bind.RemoteAccountID)
	return storedID > 0 && storedID == remoteID
}
