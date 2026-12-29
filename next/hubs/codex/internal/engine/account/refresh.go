package account

import (
	"cmp"
	"encoding/json"
	"fmt"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const subscriptionUntilField = "subscription_active_until"

var permanentRefreshCodes = map[string]bool{
	"refresh_token_expired":     true,
	"refresh_token_reused":      true,
	"refresh_token_invalidated": true,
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

// RefreshOutcome pairs the protobuf RefreshResult with SyncInfo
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

// ParseRefreshResponse parses the token endpoint response into a pure RefreshOutcome
// with zero dependency on host KV or telemetry hooks.
func ParseRefreshResponse(in *pluginv1.ParseRefreshResponseRequest, now time.Time) (RefreshOutcome, error) {
	st := in.GetStatus()
	acc := in.GetAccount()
	oldCreds, _ := ParseCredentials(acc.GetCredentialsJson())

	if in.GetTransportError() != "" {
		msg := hubcore.RedactSecrets(in.GetTransportError(), oldCreds.RefreshToken, oldCreds.AccessToken, oldCreds.IDToken)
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
		msg := hubcore.RedactSecrets(err.Error(), oldCreds.RefreshToken, oldCreds.AccessToken, oldCreds.IDToken)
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

	return buildSuccessRefreshOutcome(acc, oldCreds, tr, now), nil
}

func buildSuccessRefreshOutcome(acc *pluginv1.Account, oldCreds Credentials, tr TokenResponse, now time.Time) RefreshOutcome {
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
	if strings.TrimSpace(tr.IDToken) != "" || (id.PlanType == "free" && id.SubscriptionActiveUntil == "") {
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
	}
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
	redactedBody := hubcore.RedactSecrets(string(body), secrets...)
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
