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
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

var terminalRefreshCodes = map[string]bool{
	"invalid_grant":             true,
	"invalid_refresh_token":     true,
	"token_expired":             true,
	"refresh_token_expired":     true,
	"refresh_token_invalidated": true,
	"refresh_token_reused":      true,
	"invalid_client":            true,
}

// BuildRefreshRequest implements pluginsdk.CredentialRefresher.
func (p *Plugin) BuildRefreshRequest(_ context.Context, in *pluginv1.BuildRefreshRequestRequest) (*pluginv1.BuildRefreshRequestResponse, error) {
	acc := in.GetAccount()
	if !isOAuthType(acc.GetType()) {
		return nil, status.Error(codes.Unimplemented, "api key accounts do not refresh")
	}
	c, err := parseCredentials(acc.GetCredentialsJson())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "parse credentials: %v", err)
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

	ver, _, ua := p.resolveIdentity(c)
	return &pluginv1.BuildRefreshRequestResponse{
		Method: http.MethodPost,
		Url:    p.ep.Auth + "/oauth2/token",
		Headers: map[string]string{
			"content-type":          "application/x-www-form-urlencoded",
			"accept":                "application/json",
			"user-agent":            ua,
			"x-grok-client-version": ver,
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
		if st == http.StatusUnauthorized || terminalRefreshCodes[code] {
			errType = pluginv1.RefreshResult_ERROR_TYPE_AUTH_REJECTED
		}
		return &pluginv1.RefreshResult{
			ErrorType:    errType,
			ErrorMessage: msg,
		}, nil
	}

	var payload struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(in.GetBody(), &payload); err != nil {
		return &pluginv1.RefreshResult{
			ErrorType:    pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT,
			ErrorMessage: "decode refresh response: " + err.Error(),
		}, nil
	}
	payload.AccessToken = strings.TrimSpace(payload.AccessToken)
	payload.RefreshToken = strings.TrimSpace(payload.RefreshToken)
	payload.IDToken = strings.TrimSpace(payload.IDToken)
	if payload.AccessToken == "" {
		return &pluginv1.RefreshResult{
			ErrorType:    pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT,
			ErrorMessage: "refresh response missing access_token",
		}, nil
	}

	patch := map[string]any{
		"access_token": payload.AccessToken,
	}
	if payload.RefreshToken != "" {
		patch["refresh_token"] = payload.RefreshToken
	}
	if payload.IDToken != "" {
		patch["id_token"] = payload.IDToken
	}
	if payload.ExpiresIn > 0 {
		patch["expires_at"] = p.now().Unix() + payload.ExpiresIn
	}
	claims := mergeJWTIdentity(payload.IDToken, payload.AccessToken)
	if claims.email != "" {
		patch["email"] = claims.email
	}
	if claims.sub != "" {
		patch["user_id"] = claims.sub
	}
	if claims.principalType != "" {
		patch["principal_type"] = claims.principalType
	}
	if claims.principalID != "" {
		patch["principal_id"] = claims.principalID
	}
	if claims.teamID != "" {
		patch["team_id"] = claims.teamID
	}

	patchBytes, _ := json.Marshal(patch)
	return &pluginv1.RefreshResult{
		CredentialsPatchJson: string(patchBytes),
	}, nil
}

func oauthRefreshErrorCode(body []byte) string {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return ""
	}
	e := gjson.GetBytes(body, "error")
	if e.Type == gjson.String {
		return strings.TrimSpace(e.String())
	}
	for _, r := range []gjson.Result{
		e.Get("code"),
		e.Get("type"),
		gjson.GetBytes(body, "code"),
		gjson.GetBytes(body, "error_code"),
	} {
		if s := strings.TrimSpace(r.String()); s != "" {
			return s
		}
	}
	return ""
}
