package grokbuild

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

// BuildRefreshRequest implements pluginsdk.CredentialRefresher.
func (p *Plugin) BuildRefreshRequest(_ context.Context, in *pluginv1.BuildRefreshRequestRequest) (*pluginv1.BuildRefreshRequestResponse, error) {
	acc := in.GetAccount()
	if acc == nil {
		return nil, status.Error(codes.FailedPrecondition, "account required")
	}
	typ := acc.GetType()
	if !knownType(typ) {
		return nil, status.Errorf(codes.InvalidArgument, "unsupported account type %q", typ)
	}
	c, err := decodeAccountConfig(acc)
	if err != nil {
		return nil, err
	}
	if c.RefreshToken == "" {
		return nil, status.Errorf(codes.FailedPrecondition, "account %d has no refresh_token", acc.GetId())
	}

	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("client_id", OfficialClientID)
	form.Set("refresh_token", c.RefreshToken)
	if c.PrincipalType != "" {
		form.Set("principal_type", c.PrincipalType)
	}
	if c.PrincipalID != "" {
		form.Set("principal_id", c.PrincipalID)
	}

	ver, ident, ua := p.resolveIdentity(c)
	return &pluginv1.BuildRefreshRequestResponse{
		Method: http.MethodPost,
		Url:    p.ep.Auth + "/oauth2/token",
		Headers: map[string]string{
			"content-type":             "application/x-www-form-urlencoded",
			"accept":                   "application/json",
			"user-agent":               ua,
			"x-grok-client-version":    ver,
			"x-grok-client-identifier": ident,
		},
		BodyJson: form.Encode(),
	}, nil
}

// ParseRefreshResponse implements pluginsdk.CredentialRefresher.
// Terminal OAuth errors and HTTP 401 map to ERROR_TYPE_AUTH_REJECTED so the
// core stops retrying and prompts re-authorization; network / 5xx / 429
// failures map to ERROR_TYPE_TRANSIENT.
func (p *Plugin) ParseRefreshResponse(_ context.Context, in *pluginv1.ParseRefreshResponseRequest) (*pluginv1.RefreshResult, error) {
	if te := strings.TrimSpace(in.GetTransportError()); te != "" {
		return &pluginv1.RefreshResult{
			ErrorType:    pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT,
			ErrorMessage: textutil.Clip("cannot reach xAI token endpoint / 无法连接 xAI 令牌端点: "+te, 500),
		}, nil
	}
	st := in.GetStatus()
	if st < 200 || st >= 300 {
		code := oauthRefreshErrorCode(in.GetBody())
		msg := textutil.Clip(fmt.Sprintf("xAI token refresh status %d / 刷新令牌返回状态 %d: %s", st, st, string(in.GetBody())), 500)
		errType := pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT
		if st == http.StatusUnauthorized || oauthutil.IsTerminalRefreshCode(code) || strings.EqualFold(code, "invalid_client") {
			errType = pluginv1.RefreshResult_ERROR_TYPE_AUTH_REJECTED
		}
		return &pluginv1.RefreshResult{
			ErrorType:    errType,
			ErrorMessage: msg,
		}, nil
	}

	patch, err := p.buildCredentialsFromTokenBody(in.GetBody())
	if err != nil {
		return &pluginv1.RefreshResult{
			ErrorType:    pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT,
			ErrorMessage: "decode refresh response: " + err.Error(),
		}, nil
	}
	if id := legacyAgentID(in.GetAccount()); id != "" {
		patch["agent_id"] = id
	}
	patchBytes, _ := json.Marshal(patch)
	return &pluginv1.RefreshResult{
		CredentialsPatchJson: string(patchBytes),
	}, nil
}

// legacyAgentID returns the deterministic per-account agent_id when an account
// does not yet store one, so saving it on refresh keeps x-grok-agent-id unchanged.
func legacyAgentID(acc *pluginv1.Account) string {
	if acc.GetId() <= 0 {
		return ""
	}
	if c, err := decodeAccountConfig(acc); err != nil || c.AgentID != "" {
		return ""
	}
	return accountAgentID(acc.GetId())
}

func oauthRefreshErrorCode(body []byte) string {
	if code, _ := oauthutil.ExtractError(body); code != "" {
		return code
	}
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return ""
	}
	for _, k := range []string{"code", "error_code"} {
		if s := strings.TrimSpace(gjson.GetBytes(body, k).String()); s != "" {
			return s
		}
	}
	return ""
}
