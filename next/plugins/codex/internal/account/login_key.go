package account

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// KeyVerifyPath is the admin route verifying a per-account Codex Hub API key (cxh_ak_...).
const KeyVerifyPath = "/auth/key/verify"

// KeyVerifyRequest is the body of POST /auth/key/verify.
type KeyVerifyRequest struct {
	AccountAPIKey string `json:"account_api_key"`
	AccountID     int64  `json:"account_id,omitempty"`
}

// KeyVerifyResponse answers POST /auth/key/verify.
type KeyVerifyResponse struct {
	Credentials Credentials `json:"credentials"`
}

// HandleKeyVerify verifies a bound Codex Hub account API key (cxh_ak_...) against
// GET <hub>/api/v1/account/info and returns populated sup2api account credentials.
func (s *Service) HandleKeyVerify(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	if s.host() == nil {
		return errNotReady(), nil
	}
	var in KeyVerifyRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	key, bad := s.resolveVerifyKey(ctx, req, in)
	if bad != nil {
		return bad, nil
	}
	hubBase, bad := s.resolveVerifyHubBase()
	if bad != nil {
		return bad, nil
	}
	r, err := s.fetchHubJSON(ctx, http.MethodGet, hubBase+HubAccountInfoPath, key, nil)
	if r != nil {
		code, msg := extractHubError(r.GetBody())
		if r.GetStatus() == http.StatusForbidden && code == "account_disabled" {
			msg = cmp.Or(RedactSecrets(msg, key), "This account is disabled in Codex Hub / 该账号已在 Codex Hub 中停用")
			return pluginsdk.ErrorResponse(http.StatusForbidden, "account_disabled", msg), nil
		}
		if r.GetStatus() == http.StatusUnauthorized || r.GetStatus() == http.StatusForbidden {
			return pluginsdk.ErrorResponse(
				http.StatusBadRequest,
				"invalid_account_key",
				"Codex Hub rejected this account API key; copy an active cxh_ak_... key from Codex Hub / Codex Hub 拒绝了该单号密钥，请从 Codex Hub 复制有效的 cxh_ak_... 密钥",
			), nil
		}
	}
	if failResp := mapHubHTTPFailure(r, err, key); failResp != nil {
		return failResp, nil
	}
	creds, bad := s.credentialsFromHubPayload(unwrapHubData(r.GetBody()), key)
	if bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(KeyVerifyResponse{Credentials: creds}), nil
}

func (s *Service) resolveVerifyKey(ctx context.Context, req *pluginv1.HTTPRequest, in KeyVerifyRequest) (string, *pluginv1.HTTPResponse) {
	if in.AccountID > 0 {
		if denied := s.checkAccountUpdateScope(ctx, s.host(), req, in.AccountID); denied != nil {
			return "", denied
		}
	}
	raw := strings.TrimSpace(in.AccountAPIKey)
	if raw == "" || raw == MaskedSecret {
		return "", pluginsdk.BadRequest("account_api_key", "required", "paste the full cxh_ak_... account API key / 请粘贴完整的 cxh_ak_... 单号密钥")
	}
	if !codexprim.IsValidHeaderValue(raw) || strings.ContainsAny(raw, " \t\r\n") {
		return "", pluginsdk.BadRequest("account_api_key", "pattern", "account_api_key must not contain spaces or control characters / account_api_key 不能包含空格或控制字符")
	}
	return raw, nil
}

func (s *Service) resolveVerifyHubBase() (string, *pluginv1.HTTPResponse) {
	hubBase, err := persona.NormalizeBaseURL(s.settings().HubBaseURL)
	if err != nil || hubBase == "" {
		return "", flowError("hub_not_configured", "configure Codex Hub service URL in plugin settings first / 请先在 Codex 插件设置中配置 Codex Hub 服务地址")
	}
	return hubBase, nil
}
