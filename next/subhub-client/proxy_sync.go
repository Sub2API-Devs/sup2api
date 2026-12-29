package subhubclient

import (
	"context"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// One of these starts the message of a CodeProxySyncRejected issue, the second
// when the hub answered the management key with a 401 or 403. The console shows
// the half of its language and what follows in both.
const (
	proxyIssueText         = "Hub rejected proxy update / 远端 Hub 拒绝代理更新: "
	proxyIssueAdminKeyText = "Hub rejected proxy update (check hub_api_key) / 远端 Hub 拒绝代理更新（请检查 Hub 管理密钥）: "
)

// settleProxy records whether the hub took the proxy of a patch that had one.
func (s *Syncer) settleProxy(ctx context.Context, accountID int64, patch map[string]any, res patchResult) error {
	_, set := patch["proxy_url"]
	_, cleared := patch["clear_proxy"]
	switch {
	case s.Issues == nil || !set && !cleared:
		return nil
	case res.taken:
		return s.acceptProxy(ctx, accountID)
	case res.refusal != "":
		return s.rejectProxy(ctx, accountID, res)
	}
	return nil
}

// rejectProxy keeps the account from sending through the proxy the hub still
// has for it, or through none. An error means that this is not certain.
func (s *Syncer) rejectProxy(ctx context.Context, accountID int64, res patchResult) error {
	text := proxyIssueText
	if res.adminKeyRefused {
		text = proxyIssueAdminKeyText
	}
	// It takes the place of a ban or a verification: those are on the
	// account row as well, this is what holds its requests back.
	if err := s.Issues.SaveIssue(ctx, accountID, AccountIssue{Code: CodeProxySyncRejected, Message: text + res.refusal}); err != nil {
		return err
	}
	// The core ignores a disable a plugin asks for outside of ClassifyError
	// (CONTRACTS 42.5). Until it takes one, ModelGate and
	// Client.CheckProxy keep the account out of use, and the verdict on
	// CodeProxySyncRejected disables it.
	_, err := pluginsdk.SetAccountAutomaticState(ctx, s.Host.host(), &pluginv1.SetAccountAutomaticStateRequest{
		AccountId: accountID,
		State: &pluginv1.AccountAutomaticState{
			Action:  pluginv1.AccountAutomaticState_ACTION_DISABLE,
			Reason:  ReasonProxySyncRejected + ": " + res.refusal,
			Release: &pluginv1.AccountAutomaticState_DurationSeconds{DurationSeconds: int64(credentialDisable / time.Second)},
		},
	})
	if err != nil {
		s.Host.warn(ctx, "disable an account without its proxy", "account_id", accountID, "error", err.Error())
	}
	return nil
}

// acceptProxy ends what rejectProxy began, and nothing else: a ban or a
// verification stays. The issue goes whatever the account's status is, so that
// one disabled for another reason as well can be used once that is over.
func (s *Syncer) acceptProxy(ctx context.Context, accountID int64) error {
	issue, _, err := s.Issues.GetIssue(ctx, accountID)
	if err != nil || issue.Code != CodeProxySyncRejected {
		return err
	}
	_, err = s.Issues.ClearIssueAndRestore(ctx, accountID, ReasonProxySyncRejected)
	if c := status.Code(err); err != nil && c != codes.NotFound && c != codes.Unimplemented {
		return err
	}
	return s.Issues.DeleteIssue(ctx, accountID)
}

// FormatAccountProxyURL is a proxy as scheme://[user:pass@]host:port, "" when
// it is missing or incomplete. It has the password: never log it.
func FormatAccountProxyURL(p *pluginv1.AccountProxy) string {
	scheme, host := strings.ToLower(strings.TrimSpace(p.GetProtocol())), strings.TrimSpace(p.GetHost())
	if scheme == "" || host == "" || p.GetPort() <= 0 {
		return ""
	}
	u := url.URL{Scheme: scheme, Host: net.JoinHostPort(host, strconv.Itoa(int(p.GetPort())))}
	if p.GetUsername() != "" || p.GetPassword() != "" {
		u.User = url.UserPassword(p.GetUsername(), p.GetPassword())
	}
	return u.String()
}
