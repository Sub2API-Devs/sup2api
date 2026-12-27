package account

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

var permanentRefreshCodes = map[string]bool{
	"refresh_token_expired":     true,
	"refresh_token_reused":      true,
	"refresh_token_invalidated": true,
}

var refreshReasons = map[pluginv1.BuildRefreshRequestRequest_Reason]string{
	pluginv1.BuildRefreshRequestRequest_REASON_SCHEDULED:    RefreshReasonProactive,
	pluginv1.BuildRefreshRequestRequest_REASON_FORCED:       "forced",
	pluginv1.BuildRefreshRequestRequest_REASON_SAVED:        RefreshReasonProactive,
	pluginv1.BuildRefreshRequestRequest_REASON_UNAUTHORIZED: "unauthorized_recovery",
}

type refreshRequestBody struct {
	ClientID      string `json:"client_id"`
	GrantType     string `json:"grant_type"`
	RefreshReason string `json:"refresh_reason"`
	RefreshToken  string `json:"refresh_token"`
}

// SyncInfo carries pure post-refresh facts so the outer host adapter can notify
// clientsim without coupling refresh.go to telemetry or state packages.
type SyncInfo struct {
	PermanentRejected   bool
	RejectedToken       string
	PreviousAccessToken string
	NewAccessToken      string
	NewIDToken          string
	NewPlanType         string
	NewChatGPTAccountID string
	InstallationID      string
}

// RefreshOutcome pairs the protobuf RefreshResult returned to core with SyncInfo
// and, on success, the account's resulting plan snapshot.
type RefreshOutcome struct {
	Result       *pluginv1.RefreshResult
	Sync         SyncInfo
	Subscription Subscription
}

// IsPermanentRefreshFailure reports whether a failed token refresh is permanent
// (matching codex-rs/login/src/auth/manager.rs:classify_refresh_token_failure).
func IsPermanentRefreshFailure(st int32, code string) bool {
	c := strings.ToLower(strings.TrimSpace(code))
	return st == http.StatusUnauthorized || permanentRefreshCodes[c] ||
		(st == http.StatusBadRequest && c == "invalid_grant")
}

// RefreshReason maps core's BuildRefreshRequestRequest.Reason to codex-rs's refresh_reason.
func RefreshReason(reason pluginv1.BuildRefreshRequestRequest_Reason) string {
	if r, ok := refreshReasons[reason]; ok {
		return r
	}
	return RefreshReasonProactive
}

// BuildRefreshRequest builds POST <authBase>/oauth/token with create_default_auth_client
// headers (Content-Type: application/json, Originator, User-Agent — NO Accept: application/json,
// matching codex-rs/login/src/auth/default_client.rs:493-529 & manager.rs:495).
func BuildRefreshRequest(
	in *pluginv1.BuildRefreshRequestRequest,
	authBase string,
	settings *persona.Settings,
) (*pluginv1.BuildRefreshRequestResponse, error) {
	acc := in.GetAccount()
	if typ := acc.GetType(); !KnownAccountType(typ) {
		return nil, status.Errorf(codes.InvalidArgument, "unsupported account type %q", typ)
	}
	c, err := ParseCredentials(acc.GetCredentialsJson())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "cannot read the credentials / 无法解析凭证: "+err.Error())
	}
	if c.RefreshToken == "" {
		return nil, status.Error(codes.FailedPrecondition, "the account has no refresh_token; authorize it again / 账号没有 refresh_token，请重新授权")
	}
	a := c.ResolveAgent(settings)
	body, _ := json.Marshal(refreshRequestBody{
		ClientID:      CodexClientID,
		GrantType:     "refresh_token",
		RefreshReason: RefreshReason(in.GetReason()),
		RefreshToken:  c.RefreshToken,
	})
	base := strings.TrimRight(cmp.Or(strings.TrimSpace(authBase), DefaultAuthBase), "/")
	headers := map[string]string{
		"Content-Type": "application/json",
		"Originator":   a.Originator,
		"User-Agent":   a.UserAgent,
	}
	return &pluginv1.BuildRefreshRequestResponse{
		Method:   http.MethodPost,
		Url:      base + "/oauth/token",
		Headers:  headers,
		BodyJson: string(body),
	}, nil
}

// ParseRefreshResponse parses the token endpoint response into a pure RefreshOutcome
// with zero dependency on host KV or telemetry hooks.
func ParseRefreshResponse(in *pluginv1.ParseRefreshResponseRequest, now time.Time) (RefreshOutcome, error) {
	st := in.GetStatus()
	acc := in.GetAccount()
	oldCreds, _ := ParseCredentials(acc.GetCredentialsJson())

	if in.GetTransportError() != "" {
		msg := RedactSecrets(in.GetTransportError(), oldCreds.RefreshToken, oldCreds.AccessToken, oldCreds.IDToken)
		return RefreshOutcome{
			Result: refreshError(pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT, "cannot reach the token endpoint / 无法连接令牌端点: "+msg),
		}, nil
	}
	if st < 200 || st > 299 {
		res := buildRefreshFailure(st, in.GetBody(), oldCreds.RefreshToken, oldCreds.AccessToken, oldCreds.IDToken)
		var sync SyncInfo
		if res.GetErrorType() == pluginv1.RefreshResult_ERROR_TYPE_AUTH_REJECTED {
			sync = SyncInfo{
				PermanentRejected:   true,
				RejectedToken:       cmp.Or(oldCreds.RefreshToken, oldCreds.AccessToken),
				PreviousAccessToken: oldCreds.AccessToken,
				InstallationID:      oldCreds.EffectiveInstallationID(acc.GetId()),
			}
		}
		return RefreshOutcome{Result: res, Sync: sync}, nil
	}

	var tr TokenResponse
	if err := json.Unmarshal(in.GetBody(), &tr); err != nil {
		msg := RedactSecrets(err.Error(), oldCreds.RefreshToken, oldCreds.AccessToken, oldCreds.IDToken)
		return RefreshOutcome{
			Result: refreshError(pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT, "unreadable token response / 无法解析令牌响应: "+msg),
		}, nil
	}
	tr.AccessToken = strings.TrimSpace(tr.AccessToken)
	if tr.AccessToken == "" {
		return RefreshOutcome{
			Result: refreshError(pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT, "token response has no access_token / 令牌响应中没有 access_token"),
		}, nil
	}

	id := ParseJWTIdentity(tr.IDToken, tr.AccessToken)
	patch := map[string]any{"access_token": tr.AccessToken}
	for k, v := range map[string]string{
		"refresh_token":      strings.TrimSpace(tr.RefreshToken),
		"id_token":           strings.TrimSpace(tr.IDToken),
		"email":              id.Email,
		"plan_type":          id.PlanType,
		"chatgpt_account_id": id.AccountID,
	} {
		if v != "" {
			patch[k] = v
		}
	}
	sub := oldCreds.Subscription()
	if idt := strings.TrimSpace(tr.IDToken); idt != "" {
		// Plan and billing period come from the new token response: a new
		// id_token replaces the stored end, removing it (null) when neither
		// token carries one.
		patch[subscriptionUntilField] = nilIfEmpty(id.SubscriptionActiveUntil)
		sub.ActiveUntil = id.SubscriptionActiveUntil
	} else if id.SubscriptionActiveUntil != "" && newerSubscriptionTime(sub.ActiveUntil, id.SubscriptionActiveUntil) != sub.ActiveUntil {
		patch[subscriptionUntilField] = id.SubscriptionActiveUntil
		sub.ActiveUntil = id.SubscriptionActiveUntil
	}
	sub.Plan = cmp.Or(id.PlanType, sub.Plan)
	if sub.known() {
		sub.VerifiedAt = max(id.IssuedAt, now.Unix())
	}
	if exp := tokenExpiresAt(tr, now); exp > 0 {
		patch["expires_at"] = exp
	}
	if legacyInst := legacyInstallationID(acc, oldCreds); legacyInst != "" {
		patch["installation_id"] = legacyInst
	}
	b, _ := json.Marshal(patch)

	effInst := oldCreds.InstallationID
	if s, ok := patch["installation_id"].(string); ok && s != "" {
		effInst = s
	} else if effInst == "" && acc.GetId() > 0 {
		effInst = codexprim.AccountInstallationID(acc.GetId())
	}
	return RefreshOutcome{
		Result: &pluginv1.RefreshResult{CredentialsPatchJson: string(b)},
		Sync: SyncInfo{
			PreviousAccessToken: oldCreds.AccessToken,
			NewAccessToken:      tr.AccessToken,
			NewIDToken:          cmp.Or(strings.TrimSpace(tr.IDToken), oldCreds.IDToken),
			NewPlanType:         cmp.Or(id.PlanType, oldCreds.PlanType),
			NewChatGPTAccountID: cmp.Or(id.AccountID, oldCreds.ChatGPTAccountID),
			InstallationID:      effInst,
		},
		Subscription: sub,
	}, nil
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func legacyInstallationID(acc *pluginv1.Account, parsed Credentials) string {
	accID := acc.GetId()
	if accID <= 0 {
		return ""
	}
	cur := strings.TrimSpace(parsed.InstallationID)
	if cur != "" && !strings.EqualFold(cur, codexprim.LegacyDeterministicInstallationID(accID)) {
		return ""
	}
	if _, err := ParseCredentials(acc.GetCredentialsJson()); err != nil {
		return ""
	}
	return codexprim.NewUUIDv4()
}

func buildRefreshFailure(st int32, body []byte, secrets ...string) *pluginv1.RefreshResult {
	code := OAuthErrorCode(body)
	redactedBody := RedactSecrets(string(body), secrets...)
	msg := fmt.Sprintf("token endpoint status %d / 令牌端点返回状态 %d: %s", st, st, textutil.Clip(redactedBody, 300))
	if IsPermanentRefreshFailure(st, code) {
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

// OAuthErrorCode extracts the OAuth error code from a token endpoint JSON body
// (matching codex-rs/login/src/oauth/error.rs).
func OAuthErrorCode(body []byte) string {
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
