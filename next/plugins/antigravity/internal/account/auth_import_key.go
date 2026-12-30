package account

import (
	"cmp"
	"context"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// TokenImportPath imports a Google refresh token / JSON payload via antigravity-hub.
	TokenImportPath = "/auth/token/import"
	// KeyVerifyPath verifies an existing agh_ak_... account key via antigravity-hub.
	KeyVerifyPath = "/auth/key/verify"

	hubAccountsImportPath = "/api/v1/accounts/import"
)

// TokenImportRequest is the body of POST /auth/token/import.
type TokenImportRequest struct {
	HubAuthOptions
	RawInput     string `json:"raw_input,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	AccessToken  string `json:"access_token,omitempty"`
	Email        string `json:"email,omitempty"`
}

// AuthCredentialsResponse answers exchange, import, and key verify routes.
type AuthCredentialsResponse struct {
	Credentials Credentials        `json:"credentials"`
	Account     *RemoteAccountView `json:"account,omitempty"`
}

// HandleTokenImport imports a refresh token or JSON credential bundle via antigravity-hub.
func (s *Service) HandleTokenImport(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if bad := s.hub.SignedIn(req); bad != nil {
		return bad, nil
	}
	var in TokenImportRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	rawIn := strings.TrimSpace(in.RawInput)
	refTok := strings.TrimSpace(in.RefreshToken)
	accTok := strings.TrimSpace(in.AccessToken)
	if rawIn == "" && refTok == "" {
		return pluginsdk.BadRequest("raw_input", "required", "paste a refresh token (1//...) or credential JSON / 请粘贴 Refresh Token（1//...）或凭证 JSON"), nil
	}
	if email := strings.TrimSpace(in.Email); !hubcfg.IsValidHeaderValue(email) {
		return pluginsdk.BadRequest("email", "pattern", "email must not contain control characters / email 不能包含控制字符"), nil
	}
	call, bad := s.beginAuth(ctx, req, in.HubAuthOptions, map[string]string{
		"raw_input": rawIn, "refresh_token": refTok, "access_token": accTok, "email": in.Email,
	}, subhubclient.AuthSession{})
	if bad != nil {
		return bad, nil
	}
	call.Secrets = append(call.Secrets, refTok, accTok, rawIn)
	r, bad := call.Post(ctx, hubAccountsImportPath)
	if bad != nil {
		return bad, nil
	}
	resp, bad := s.finalizeAuthAccountPayload(ctx, in.AccountID, hubData(r.GetBody()))
	if bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(resp), nil
}

// HandleKeyVerify verifies an existing agh_ak_... account key. It only reads:
// nothing is stored for account_id until the account itself is saved.
func (s *Service) HandleKeyVerify(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return s.hub.HandleKeyVerify(ctx, req, subhubclient.HubAccountSelfPath, func(self subhubclient.AccountSelf, key string) any {
		view := parseRemoteAccountView(gjson.ParseBytes(self.Data), self.RemoteAccountID)
		return AuthCredentialsResponse{Credentials: credentialsFromRemoteView(view, key), Account: &view}
	})
}

func (s *Service) finalizeAuthAccountPayload(
	ctx context.Context,
	localAccountID int64,
	data gjson.Result,
) (AuthCredentialsResponse, *pluginv1.HTTPResponse) {
	accObj := data.Get("account")
	if !accObj.IsObject() {
		accObj = data
	}
	key := cmp.Or(
		strings.TrimSpace(data.Get("account_api_key").Str),
		strings.TrimSpace(data.Get("api_key").Str),
		strings.TrimSpace(accObj.Get("account_api_key").Str),
	)
	if key == "" {
		return AuthCredentialsResponse{}, upstreamError("upstream_error", "Antigravity Hub response is missing account_api_key / Antigravity Hub 响应缺少 account_api_key")
	}
	view := parseRemoteAccountView(accObj, 0)
	creds := credentialsFromRemoteView(view, key)
	s.refreshReauthorizedAccount(ctx, localAccountID, key, view)
	return AuthCredentialsResponse{Credentials: creds, Account: &view}, nil
}

func putTrimmed(m map[string]any, key, val string) {
	if v := strings.TrimSpace(val); v != "" {
		m[key] = v
	}
}
