package account

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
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
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	h := s.host()
	if h == nil {
		return errNotReady(), nil
	}
	var in AccountRemoteRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	if in.AccountID <= 0 {
		return pluginsdk.BadRequest("account_id", "required", "account_id is required / 缺少 account_id"), nil
	}
	if denied := s.checkAccountReadScope(ctx, h, req, in.AccountID); denied != nil {
		return denied, nil
	}
	acc, err := h.Account(ctx, in.AccountID)
	if status.Code(err) == codes.NotFound {
		return pluginsdk.ErrorResponse(http.StatusNotFound, "account_not_found", "no such ChatGPT (Codex) account / 找不到该 ChatGPT（Codex）账号"), nil
	}
	if err != nil {
		return pluginsdk.Unavailable("read the account / 读取账号失败: " + err.Error()), nil
	}
	if !KnownAccountType(acc.GetType()) {
		return pluginsdk.BadRequest("account_id", "account_type", "not a ChatGPT (Codex) account / 不是 ChatGPT（Codex）账号"), nil
	}

	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	bind, _ := s.LoadHubBinding(ctx, in.AccountID)
	remoteID := cmp.Or(creds.RemoteAccountID, bind.RemoteAccountID)
	acctKey := subhubclient.CleanSecret(creds.AccountAPIKey)
	st := s.settings()
	hubBase, urlErr := persona.NormalizeBaseURL(st.HubBaseURL)
	hubKey := subhubclient.CleanSecret(st.HubAPIKey)

	if urlErr != nil || hubBase == "" {
		return pluginsdk.DataResponse(AccountRemoteResponse{
			Reachable: false,
			Warning:   "Codex Hub service URL is not configured / 未配置 Codex Hub 服务地址",
		}), nil
	}
	if acctKey == "" && (remoteID <= 0 || hubKey == "") {
		return pluginsdk.DataResponse(AccountRemoteResponse{
			Reachable: false,
			Warning:   "account has no bound Codex Hub key or remote ID / 账号尚未绑定 Codex Hub 密钥或远端 ID",
		}), nil
	}

	r, fErr := s.fetchLiveAccountFromHub(ctx, hubBase, hubKey, remoteID, acctKey, bind.KeyHash)
	if !hubSucceeded(r, fErr) {
		return pluginsdk.DataResponse(AccountRemoteResponse{
			Reachable: false,
			Warning:   describeHubFailure(r, fErr, hubKey, acctKey),
		}), nil
	}

	accObj := unwrapHubAccountObject(r.GetBody())
	view := parseRemoteAccountView(accObj, remoteID, s.now().Unix())
	s.cacheRemoteAccountState(ctx, in.AccountID, acctKey, accObj, view)
	return pluginsdk.DataResponse(AccountRemoteResponse{
		Reachable: true,
		Account:   &view,
	}), nil
}

func (s *Service) fetchLiveAccountFromHub(
	ctx context.Context,
	hubBase, hubKey string,
	remoteID int64,
	acctKey, bindKeyHash string,
) (*pluginv1.ExecutionHTTPResponse, error) {
	if remoteID > 0 && hubKey != "" {
		urlStr := hubBase + subhubclient.HubAccountsPrefix + strconv.FormatInt(remoteID, 10)
		r, err := s.sendHub(ctx, subhubclient.Request{
			Method: http.MethodGet, URL: urlStr, Bearer: hubKey,
			Headers: subhubclient.VerifyKeyHashHeaders(persona.HubIdentity, acctKey, bindKeyHash),
		})
		if err == nil && r != nil && r.GetStatus() == http.StatusNotFound && acctKey != "" {
			return s.fetchHubJSON(ctx, http.MethodGet, hubBase+subhubclient.HubAccountInfoPath, acctKey, nil)
		}
		return r, err
	}
	return s.fetchHubJSON(ctx, http.MethodGet, hubBase+subhubclient.HubAccountInfoPath, acctKey, nil)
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

func (s *Service) checkAccountReadScope(
	ctx context.Context,
	h pluginsdk.Host,
	req *pluginv1.HTTPRequest,
	accountID int64,
) *pluginv1.HTTPResponse {
	if h == nil || h.Client() == nil {
		return nil
	}
	resp := pluginsdk.RequireAccounts(ctx, h, req, manifest.AccountsRead, accountID)
	if resp == nil || resp.GetStatus() != http.StatusServiceUnavailable {
		return resp
	}
	if _, err := pluginsdk.ResolveAccountScope(ctx, h, req, manifest.AccountsRead, accountID); status.Code(err) == codes.Unimplemented {
		return nil
	}
	return resp
}
