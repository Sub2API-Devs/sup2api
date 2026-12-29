package account

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// AccountRemotePath is the admin route returning an account's live authoritative configuration from codex-hub.
const AccountRemotePath = "/account/remote"

// AccountRemoteRequest is the JSON body of POST /account/remote.
type AccountRemoteRequest struct {
	AccountID int64 `json:"account_id"`
}

// RemoteAccountView holds an account's authoritative identity, subscription, and automation settings from codex-hub.
type RemoteAccountView struct {
	RemoteAccountID         int64            `json:"remote_account_id,omitempty"`
	Email                   string           `json:"email,omitempty"`
	PlanType                string           `json:"plan_type,omitempty"`
	ChatGPTAccountID        string           `json:"chatgpt_account_id,omitempty"`
	ExpiresAt               int64            `json:"expires_at,omitempty"`
	SubscriptionActiveUntil string           `json:"subscription_active_until,omitempty"`
	SubscriptionVerifiedAt  int64            `json:"subscription_verified_at,omitempty"`
	InstallationID          string           `json:"installation_id,omitempty"`
	UserAgent               string           `json:"user_agent"`
	Originator              string           `json:"originator"`
	PinUserAgentVersion     bool             `json:"pin_user_agent_version"`
	AutoResetMode           string           `json:"auto_reset_mode"`
	AutoResetThresholdDir   string           `json:"auto_reset_threshold_dir,omitempty"`
	AutoResetDays           *float64         `json:"auto_reset_days"`
	AutoCreditsMode         string           `json:"auto_credits_mode"`
	Credits                 *CreditsSnapshot `json:"credits,omitempty"`
}

// AccountRemoteResponse answers POST /account/remote.
type AccountRemoteResponse struct {
	Reachable bool               `json:"reachable"`
	Warning   string             `json:"warning,omitempty"`
	Account   *RemoteAccountView `json:"account,omitempty"`
}

// HandleAccountRemote fetches the live account state from codex-hub (preferring admin GET /api/v1/accounts/:id
// and falling back to GET /api/v1/account/info) while refreshing local binding, subscription, Credits, and policy caches.
func (s *Service) HandleAccountRemote(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if bad := s.hub.SignedIn(req); bad != nil {
		return bad, nil
	}
	var in AccountRemoteRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	acc, bad := s.hub.FetchAccount(ctx, req, manifest.AccountsRead, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	hubBase, hubKey := s.hub.Connection()
	if hubBase == "" {
		return unreachableRemote("Codex Hub service URL is not configured / 未配置 Codex Hub 服务地址"), nil
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	acctKey := subhubclient.CleanSecret(creds.AccountAPIKey)
	r, asked, err := s.hub.RemoteAccount(ctx, acc)
	if !asked {
		return unreachableRemote("account has no bound Codex Hub key or remote ID / 账号尚未绑定 Codex Hub 密钥或远端 ID"), nil
	}
	if !hubSucceeded(r, err) {
		return unreachableRemote(describeHubFailure(r, err, hubKey, acctKey)), nil
	}
	accObj := unwrapHubAccountObject(r.GetBody())
	view := parseRemoteAccountView(accObj, creds.RemoteAccountID, s.now().Unix())
	s.cacheRemoteAccountState(ctx, in.AccountID, acctKey, accObj, view)
	return pluginsdk.DataResponse(AccountRemoteResponse{Reachable: true, Account: &view}), nil
}

func unreachableRemote(warning string) *pluginv1.HTTPResponse {
	return pluginsdk.DataResponse(AccountRemoteResponse{Warning: warning})
}

func unwrapHubAccountObject(body []byte) gjson.Result {
	data := hubData(body)
	if accObj := data.Get("account"); accObj.IsObject() {
		return accObj
	}
	return data
}

func parseRemoteAccountView(accObj gjson.Result, fallbackRemoteID, nowUnix int64) RemoteAccountView {
	remID := max(cmp.Or(accObj.Get("account_id").Int(), accObj.Get("id").Int(), fallbackRemoteID), 0)
	plan := codexprim.NormalizePlanType(cmp.Or(accObj.Get("plan_type").Str, accObj.Get("plan").Str))
	until := NormalizeSubscriptionTime(cmp.Or(accObj.Get("subscription_active_until").Str, accObj.Get("active_until").Str))
	if plan == "free" {
		until = ""
	}
	verUnix := parseHubVerifiedAtSeconds(accObj)
	expMs := parseHubTokenExpiresMillis(accObj)
	instID := strings.TrimSpace(accObj.Get("installation_id").Str)
	if b, ver, ok := codexprim.ParseUUIDBytes(instID); ok && ver == 4 {
		instID = codexprim.FormatUUID(b)
	}
	ov := parseSummaryAccountOverride(accObj)
	var creditsPtr *CreditsSnapshot
	if snap, okSnap := extractHubCreditsSnapshot(accObj, nowUnix); okSnap {
		creditsPtr = &snap
	}
	return RemoteAccountView{
		RemoteAccountID:         remID,
		Email:                   strings.TrimSpace(accObj.Get("email").Str),
		PlanType:                plan,
		ChatGPTAccountID:        strings.TrimSpace(accObj.Get("chatgpt_account_id").Str),
		ExpiresAt:               expMs,
		SubscriptionActiveUntil: until,
		SubscriptionVerifiedAt:  verUnix,
		InstallationID:          instID,
		UserAgent:               strings.TrimSpace(accObj.Get("user_agent").Str),
		Originator:              strings.TrimSpace(accObj.Get("originator").Str),
		PinUserAgentVersion:     accObj.Get("pin_user_agent_version").Bool(),
		AutoResetMode:           ov.AutoResetMode,
		AutoResetThresholdDir:   ov.OverrideThresholdDir,
		AutoResetDays:           ov.OverrideDays,
		AutoCreditsMode:         ov.AutoCreditsMode,
		Credits:                 creditsPtr,
	}
}

func parseHubVerifiedAtSeconds(accObj gjson.Result) int64 {
	for _, k := range []string{"subscription_verified_at", "verified_at"} {
		v := accObj.Get(k)
		if !v.Exists() || v.Type == gjson.Null {
			continue
		}
		if parsed, ok := parseFlexibleUnixSeconds(json.RawMessage(v.Raw)); ok && parsed > 0 {
			return parsed
		}
	}
	return 0
}

func parseHubTokenExpiresMillis(accObj gjson.Result) int64 {
	for _, k := range []string{"token_expires_at", "expires_at"} {
		v := accObj.Get(k)
		if !v.Exists() || v.Type == gjson.Null {
			continue
		}
		if parsed, ok := parseFlexibleUnixMillis(json.RawMessage(v.Raw)); ok && parsed > 0 {
			return parsed
		}
	}
	return 0
}

func (s *Service) cacheRemoteAccountState(
	ctx context.Context,
	localID int64,
	acctKey string,
	accObj gjson.Result,
	view RemoteAccountView,
) {
	if view.RemoteAccountID > 0 || acctKey != "" {
		s.StoreHubBinding(ctx, localID, view.RemoteAccountID, acctKey)
	}
	sub := Subscription{
		Plan:        view.PlanType,
		ActiveUntil: view.SubscriptionActiveUntil,
		ExpiresAt:   view.ExpiresAt,
		VerifiedAt:  view.SubscriptionVerifiedAt,
	}
	if sub.known() {
		if sub.VerifiedAt <= 0 {
			sub.VerifiedAt = s.now().Unix()
		}
		s.StoreSubscription(ctx, localID, sub)
	}
	s.cacheSummaryExtras(ctx, localID, accObj)
	s.SetAccountOverride(localID, AccountOverride{
		AutoResetMode:        view.AutoResetMode,
		OverrideThresholdDir: view.AutoResetThresholdDir,
		OverrideDays:         cloneFloat64Ptr(view.AutoResetDays),
		AutoCreditsMode:      view.AutoCreditsMode,
	})
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
