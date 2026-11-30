package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

// Credential refresh (CONTRACTS §48): the plugin describes the request and
// reads the answer; the core decides when, sends it through the account's
// proxy under a cluster lock and saves the patch (the refresh token rotates).

// permanentRefreshCodes are the error codes after which the refresh token
// can never work again, as the Codex CLI classifies a refresh failure
// (codex-rs login/src/auth/manager.rs classify_refresh_token_failure).
var permanentRefreshCodes = map[string]bool{
	"refresh_token_expired":     true,
	"refresh_token_reused":      true,
	"refresh_token_invalidated": true,
}

// refreshPermanent reports a failed refresh the Codex CLI treats as
// permanent: a 401, a permanent code, or a 400 invalid_grant. Every other
// failure is temporary.
func refreshPermanent(status int32, code string) bool {
	code = strings.ToLower(code)
	return status == http.StatusUnauthorized || permanentRefreshCodes[code] ||
		(status == http.StatusBadRequest && code == "invalid_grant")
}

// refreshReasons maps why the core renews (BuildRefreshRequestRequest.reason,
// CONTRACTS §141.3) to the refresh_reason the Codex CLI sends
// (codex-rs login/src/auth/manager.rs RefreshReason): the sweep and the
// renewal right after a save renew credentials close to their expiry
// (beforeExpirySec), which the CLI calls proactive_expiry; an
// administrator's refresh is forced and the one after an upstream 401
// unauthorized_recovery.
var refreshReasons = map[pluginv1.BuildRefreshRequestRequest_Reason]string{
	pluginv1.BuildRefreshRequestRequest_REASON_SCHEDULED:    RefreshReasonProactive,
	pluginv1.BuildRefreshRequestRequest_REASON_FORCED:       "forced",
	pluginv1.BuildRefreshRequestRequest_REASON_SAVED:        RefreshReasonProactive,
	pluginv1.BuildRefreshRequestRequest_REASON_UNAUTHORIZED: "unauthorized_recovery",
}

// refreshReason is the refresh_reason of a renewal for the core's reason; a
// core that gives none gets the CLI's proactive_expiry.
func refreshReason(reason pluginv1.BuildRefreshRequestRequest_Reason) string {
	if r, ok := refreshReasons[reason]; ok {
		return r
	}
	return RefreshReasonProactive
}

type refreshRequestBody struct {
	ClientID      string `json:"client_id"`
	GrantType     string `json:"grant_type"`
	RefreshReason string `json:"refresh_reason"`
	RefreshToken  string `json:"refresh_token"`
}

// BuildRefreshRequest implements pluginsdk.CredentialRefresher: POST
// <auth>/oauth/token, JSON {client_id, grant_type: "refresh_token",
// refresh_reason, refresh_token}, matching `request_chatgpt_token_refresh`
// in `codex-rs/login/src/auth/manager.rs`; refresh_reason is the core's
// reason (refreshReason).
//
// Credentials without a refresh token answer FAILED_PRECONDITION, which the
// core records like a refusal until the account is authorized again.
func (p *Plugin) BuildRefreshRequest(_ context.Context, in *pluginv1.BuildRefreshRequestRequest) (*pluginv1.BuildRefreshRequestResponse, error) {
	acc := in.GetAccount()
	if typ := acc.GetType(); !knownType(typ) {
		return nil, status.Errorf(codes.InvalidArgument, "unsupported account type %q", typ)
	}
	c, err := parseCredentials(acc.GetCredentialsJson())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "cannot read the credentials / 无法解析凭证: "+err.Error())
	}
	if c.RefreshToken == "" {
		return nil, status.Error(codes.FailedPrecondition, "the account has no refresh_token; authorize it again / 账号没有 refresh_token，请重新授权")
	}
	a := p.agent(c)
	body, _ := json.Marshal(refreshRequestBody{
		ClientID:      CodexClientID,
		GrantType:     "refresh_token",
		RefreshReason: refreshReason(in.GetReason()),
		RefreshToken:  c.RefreshToken,
	})
	h := map[string]string{"Accept": "application/json", "Content-Type": "application/json", "User-Agent": a.UserAgent, "Originator": a.Originator}
	return &pluginv1.BuildRefreshRequestResponse{Method: http.MethodPost, Url: p.ep.Auth + "/oauth/token", Headers: h, BodyJson: string(body)}, nil
}

// tokenResponse is the answer of the token endpoint.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// expiresAt is now + expires_in, else the access token's exp claim, else 0.
func (p *Plugin) expiresAt(tr tokenResponse) int64 {
	if tr.ExpiresIn > 0 {
		return p.currentTime().Unix() + tr.ExpiresIn
	}
	return tokenExpiry(tr.AccessToken)
}

// ParseRefreshResponse implements pluginsdk.CredentialRefresher. A success
// saves access_token and expires_at, plus refresh_token (rotated), id_token
// and the identity fields read from it, when the answer carries them, and
// the derived installation_id of an account authorized before 0.3.0
// (legacyInstallationID). A permanent failure (refreshPermanent) is
// AUTH_REJECTED (authorize again); anything else is TRANSIENT.
func (p *Plugin) ParseRefreshResponse(_ context.Context, in *pluginv1.ParseRefreshResponseRequest) (*pluginv1.RefreshResult, error) {
	st := in.GetStatus()
	switch {
	case in.GetTransportError() != "":
		return refreshError(pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT, "cannot reach the token endpoint / 无法连接令牌端点: "+in.GetTransportError()), nil
	case st < 200 || st > 299:
		return refreshFailure(st, in.GetBody()), nil
	}
	var tr tokenResponse
	if err := json.Unmarshal(in.GetBody(), &tr); err != nil {
		return refreshError(pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT, "unreadable token response / 无法解析令牌响应: "+err.Error()), nil
	}
	tr.AccessToken = strings.TrimSpace(tr.AccessToken)
	if tr.AccessToken == "" {
		return refreshError(pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT, "token response has no access_token / 令牌响应中没有 access_token"), nil
	}
	patch := p.refreshPatch(tr)
	if id := legacyInstallationID(in.GetAccount()); id != "" {
		patch["installation_id"] = id
	}
	b, _ := json.Marshal(patch)
	return &pluginv1.RefreshResult{CredentialsPatchJson: string(b)}, nil
}

// legacyInstallationID is the installation_id a refresh saves for an
// account authorized before 0.3.0, "" for one that has its own: the id
// BuildUpstream already derives for it (installationID of the account id),
// so saving it changes nothing the upstream sees (docs/PLUGIN-CODEX.md 26.6).
func legacyInstallationID(acc *pluginv1.Account) string {
	if acc.GetId() <= 0 {
		return ""
	}
	if c, err := parseCredentials(acc.GetCredentialsJson()); err != nil || c.InstallationID != "" {
		return ""
	}
	return installationID(acc.GetId())
}

// refreshPatch is the credentials patch of a refreshed token answer: the
// access token and its expiry, and whatever of the rotated refresh token,
// the id_token and the identity fields the answer carries.
func (p *Plugin) refreshPatch(tr tokenResponse) map[string]any {
	id := parseIdentity(tr.IDToken, tr.AccessToken)
	patch := map[string]any{"access_token": tr.AccessToken}
	for k, v := range map[string]string{
		"refresh_token": strings.TrimSpace(tr.RefreshToken), "id_token": strings.TrimSpace(tr.IDToken),
		"email": id.Email, "plan_type": id.PlanType, "chatgpt_account_id": id.AccountID,
	} {
		if v != "" {
			patch[k] = v
		}
	}
	if exp := p.expiresAt(tr); exp > 0 {
		patch["expires_at"] = exp
	}
	return patch
}

// refreshFailure is the result of a refusal of the token endpoint.
func refreshFailure(st int32, body []byte) *pluginv1.RefreshResult {
	code := oauthErrorCode(body)
	msg := fmt.Sprintf("token endpoint status %d / 令牌端点返回状态 %d: %s", st, st, textutil.Clip(string(body), 300))
	if refreshPermanent(st, code) {
		if code != "" {
			code = " (" + code + ")"
		}
		return refreshError(pluginv1.RefreshResult_ERROR_TYPE_AUTH_REJECTED, "refresh token refused"+code+"; authorize the account again / 刷新令牌被拒绝，需重新授权: "+msg)
	}
	return refreshError(pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT, msg)
}

func refreshError(t pluginv1.RefreshResult_ErrorType, msg string) *pluginv1.RefreshResult {
	return &pluginv1.RefreshResult{ErrorType: t, ErrorMessage: textutil.Clip(msg, 500)}
}

// oauthErrorCode reads the error code of a token endpoint answer where the
// Codex CLI reads it (codex-rs login/src/oauth/error.rs): the OAuth
// {"error":"invalid_grant"} form, then {"error":{"code"}}, then a top-level
// code. Empty when there is none.
func oauthErrorCode(body []byte) string {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return ""
	}
	for _, path := range []string{"error", "error.code", "code", "error_code"} {
		if r := gjson.GetBytes(body, path); r.Type == gjson.String {
			if s := strings.TrimSpace(r.Str); s != "" {
				return s
			}
		}
	}
	return ""
}
