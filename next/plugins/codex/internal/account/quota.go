package account

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// UsagePath is the ChatGPT Codex usage endpoint under the ChatGPT root.
	UsagePath = "/backend-api/wham/usage"
	// LunaReserveHeader is sent by the official TUI on non-FedRAMP usage queries.
	LunaReserveHeader = "x-openai-codex-luna-reserve"

	// AutoLimitClearPrefix matches all automatic rate/spend/quota disables set by this plugin
	// ("Codex usage limit reached", "Codex spend limit reached", "Codex quota or plan limit reached")
	// while leaving administrative disables and 401/403 blocks untouched.
	AutoLimitClearPrefix = "Codex "

	// Auxiliary request kind identifiers passed to AuxHeaderDecorator.
	AuxKindQuota        = "quota"
	AuxKindResetList    = "reset_list"
	AuxKindResetConsume = "reset_consume"
	AuxKindTest         = "test"

	maxResetUnix  = 253402300799
	maxResetAfter = 400 * 24 * 3600
	maxSnippetLen = 200
)

var usageWindowKeys = []string{"5h", "7d"}

// QuotaOutcome holds the parsed QuotaResult plus optional discovered plan_type,
// reset-credit count, and Credits balance snapshot.
type QuotaOutcome struct {
	Result            *pluginv1.QuotaResult
	ObservedPlanType  string
	ResetCreditsCount *int
	Credits           *CreditsSnapshot
}

// QuotaHeadersFromManifest extracts codex_device quota headers from manifest.json.
func QuotaHeadersFromManifest(manifestJSON []byte) ([]manifest.QuotaHeader, error) {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		return nil, fmt.Errorf("codex: read the manifest: %w", err)
	}
	for _, t := range m.AccountTypes {
		if t.ID == TypeDevice && t.Quota != nil && len(t.Quota.Headers) > 0 {
			return t.Quota.Headers, nil
		}
	}
	return nil, errors.New("codex: the manifest declares no codex_device quota headers")
}

// UsedUpUntil returns the latest reset timestamp among any 100%-utilized usage
// windows reported on an HTTP 429 response.
func UsedUpUntil(quotaHeaders []manifest.QuotaHeader, in *pluginv1.ClassifyErrorRequest, now time.Time) (until time.Time, ok bool) {
	if in.GetStatus() != http.StatusTooManyRequests || len(quotaHeaders) == 0 {
		return until, false
	}
	get := func(name string) string { return codexprim.LookupHeaderCI(in.GetHeaders(), strings.ToLower(name)) }
	for _, w := range manifest.ReadQuotaHeaders(quotaHeaders, get, now) {
		if w.Utilization >= 100 && w.ResetsAt != nil && w.ResetsAt.After(now) && w.ResetsAt.After(until) {
			until = *w.ResetsAt
		}
	}
	return until, !until.IsZero()
}

// BackendHeaders returns the official client headers sent to ChatGPT /wham/* endpoints.
func BackendHeaders(c Credentials, settings *persona.Settings) map[string]string {
	agent := c.ResolveAgent(settings)
	h := map[string]string{
		"user-agent":    agent.UserAgent,
		"authorization": "Bearer " + c.AccessToken,
		"accept":        "*/*",
	}
	if c.ChatGPTAccountID != "" {
		h["chatgpt-account-id"] = c.ChatGPTAccountID
	}
	if IsFedRAMP(c.IDToken) {
		h[FedRAMPHeader] = "true"
	}
	return h
}

// LiftUsageLimit constructs the AccountAutomaticState clear action scoped to
// AutoLimitClearPrefix ("Codex ") so usage, spend, and quota limits clear on recovery
// while administrative disables and 401/403 blocks remain intact.
func LiftUsageLimit() *pluginv1.AccountAutomaticState {
	return &pluginv1.AccountAutomaticState{
		Action:            pluginv1.AccountAutomaticState_ACTION_CLEAR,
		ClearReasonPrefix: AutoLimitClearPrefix,
	}
}

// BuildQuotaRequest builds GET <chatGPTBase>/backend-api/wham/usage and invokes
// the optional decorate callback if non-nil.
func BuildQuotaRequest(
	ctx context.Context,
	in *pluginv1.BuildQuotaRequestRequest,
	chatGPTBase string,
	settings *persona.Settings,
	decorate AuxHeaderDecorator,
) (*pluginv1.BuildQuotaRequestResponse, error) {
	acc := in.GetAccount()
	if !KnownAccountType(acc.GetType()) {
		return nil, status.Errorf(codes.InvalidArgument, "unknown account type %q", acc.GetType())
	}
	c, err := ParseCredentials(acc.GetCredentialsJson())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "cannot read the credentials / 无法解析凭证: "+err.Error())
	}
	if c.AccessToken == "" {
		return nil, status.Error(codes.FailedPrecondition, "the account has no access_token; authorize it again / 账号没有 access_token，请重新授权")
	}
	base := strings.TrimRight(cmp.Or(strings.TrimSpace(chatGPTBase), DefaultChatGPTBase), "/")
	urlStr := base + UsagePath
	h := BackendHeaders(c, settings)
	if !IsFedRAMP(c.IDToken) {
		h[LunaReserveHeader] = "1"
	}
	if decorate != nil {
		decorate(ctx, acc, AuxKindQuota, urlStr, h)
	}
	return &pluginv1.BuildQuotaRequestResponse{
		Method:  http.MethodGet,
		Url:     urlStr,
		Headers: h,
	}, nil
}

type usageWindow struct {
	UsedPercent        *float64 `json:"used_percent"`
	LimitWindowSeconds *float64 `json:"limit_window_seconds"`
	ResetAfterSeconds  *float64 `json:"reset_after_seconds"`
	ResetAt            *float64 `json:"reset_at"`
}

type usageResponse struct {
	PlanType  string `json:"plan_type"`
	RateLimit *struct {
		Allowed         *bool        `json:"allowed"`
		LimitReached    *bool        `json:"limit_reached"`
		PrimaryWindow   *usageWindow `json:"primary_window"`
		SecondaryWindow *usageWindow `json:"secondary_window"`
	} `json:"rate_limit"`
	ResetCredits *struct {
		AvailableCount *int `json:"available_count"`
	} `json:"rate_limit_reset_credits"`
	Credits *usageCreditsWire `json:"credits"`
}

func (u *usageWindow) quotaWindow(now time.Time) (*pluginv1.QuotaWindow, bool) {
	if u == nil || u.LimitWindowSeconds == nil {
		return nil, false
	}
	minutes := *u.LimitWindowSeconds / 60
	if math.IsNaN(minutes) || math.IsInf(minutes, 0) {
		return nil, false
	}
	key := manifest.QuotaWindowKey(strconv.FormatInt(int64(math.Round(minutes)), 10))
	if key == "" {
		return nil, false
	}
	w := &pluginv1.QuotaWindow{Key: key}
	if v := u.UsedPercent; v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0 {
		w.Utilization = *v
	} else {
		w.UtilizationUnknown = true
	}
	switch {
	case u.ResetAt != nil && *u.ResetAt > 0 && !math.IsInf(*u.ResetAt, 0):
		at := *u.ResetAt
		if at > 1e11 {
			at /= 1000
		}
		w.ResetsAtUnix = int64(at)
	case u.ResetAfterSeconds != nil && *u.ResetAfterSeconds >= 0 && *u.ResetAfterSeconds <= maxResetAfter:
		w.ResetsAtUnix = now.Add(time.Duration(*u.ResetAfterSeconds * float64(time.Second))).Unix()
	}
	if w.ResetsAtUnix > maxResetUnix {
		w.ResetsAtUnix = 0
	}
	return w, true
}

func moreUsedWindow(a, b *pluginv1.QuotaWindow) bool {
	if a.UtilizationUnknown != b.UtilizationUnknown {
		return !a.UtilizationUnknown
	}
	if a.Utilization != b.Utilization {
		return a.Utilization > b.Utilization
	}
	return a.ResetsAtUnix > b.ResetsAtUnix
}

func upsertQuotaWindow(out []*pluginv1.QuotaWindow, w *pluginv1.QuotaWindow) []*pluginv1.QuotaWindow {
	for i, o := range out {
		if o.Key == w.Key {
			if moreUsedWindow(w, o) {
				out[i] = w
			}
			return out
		}
	}
	return append(out, w)
}

func hasQuotaWindowKey(out []*pluginv1.QuotaWindow, key string) bool {
	for _, w := range out {
		if w.Key == key {
			return true
		}
	}
	return false
}

func (r usageResponse) windows(now time.Time) []*pluginv1.QuotaWindow {
	var out []*pluginv1.QuotaWindow
	if r.RateLimit != nil {
		for _, u := range []*usageWindow{r.RateLimit.PrimaryWindow, r.RateLimit.SecondaryWindow} {
			if w, ok := u.quotaWindow(now); ok {
				out = upsertQuotaWindow(out, w)
			}
		}
	}
	for _, key := range usageWindowKeys {
		if !hasQuotaWindowKey(out, key) {
			out = append(out, &pluginv1.QuotaWindow{Key: key, UtilizationUnknown: true})
		}
	}
	return out
}

func (r usageResponse) recovered() bool {
	rl := r.RateLimit
	if rl == nil || rl.LimitReached == nil || *rl.LimitReached || (rl.Allowed != nil && !*rl.Allowed) {
		return false
	}
	seen := false
	for _, u := range []*usageWindow{rl.PrimaryWindow, rl.SecondaryWindow} {
		if u == nil {
			continue
		}
		if u.UsedPercent == nil || math.IsNaN(*u.UsedPercent) || *u.UsedPercent >= 100 {
			return false
		}
		seen = true
	}
	return seen
}

// ParseQuotaResponse parses GET /backend-api/wham/usage into a pure QuotaOutcome.
func ParseQuotaResponse(in *pluginv1.ParseQuotaResponseRequest, now time.Time) (QuotaOutcome, error) {
	c, _ := ParseCredentials(in.GetAccount().GetCredentialsJson())
	st := in.GetStatus()
	switch {
	case st == 0:
		return QuotaOutcome{
			Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "cannot reach the usage endpoint / 无法连接用量接口: "+snippetText(in.GetTransportError(), c.AccessToken, c.RefreshToken, c.IDToken)),
		}, nil
	case st == http.StatusUnauthorized || st == http.StatusForbidden:
		return QuotaOutcome{
			Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED, usageStatusMessage(st, in.GetBody(), c.AccessToken, c.RefreshToken, c.IDToken)),
		}, nil
	case st < 200 || st > 299:
		return QuotaOutcome{
			Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, usageStatusMessage(st, in.GetBody(), c.AccessToken, c.RefreshToken, c.IDToken)),
		}, nil
	}

	var u usageResponse
	if err := json.Unmarshal(in.GetBody(), &u); err != nil {
		msg := RedactSecrets(err.Error(), c.AccessToken, c.RefreshToken, c.IDToken)
		return QuotaOutcome{
			Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "unreadable usage response / 无法解析用量响应: "+msg),
		}, nil
	}

	res := &pluginv1.QuotaResult{Windows: u.windows(now)}
	if u.recovered() {
		res.AutomaticState = LiftUsageLimit()
	}
	var resetCnt *int
	if u.ResetCredits != nil && u.ResetCredits.AvailableCount != nil {
		n := *u.ResetCredits.AvailableCount
		resetCnt = &n
	}
	return QuotaOutcome{
		Result:            res,
		ObservedPlanType:  codexprim.NormalizePlanType(u.PlanType),
		ResetCreditsCount: resetCnt,
		Credits:           u.Credits.snapshot(now.Unix()),
	}, nil
}

// ParseAndCacheQuotaResponse parses a quota response and, on 2xx success, caches
// reset-credit counts, Credits balance snapshots, verified plan metadata, and
// checks whether a full 7d window qualifies for automatic reset.
func (s *Service) ParseAndCacheQuotaResponse(ctx context.Context, in *pluginv1.ParseQuotaResponseRequest) (QuotaOutcome, error) {
	acc := in.GetAccount()
	if in.GetStatus() > 0 {
		s.recordAuxResponseCookies(ctx, acc, s.ep.ChatGPT+UsagePath, in.GetHeaders())
	}
	id := acc.GetId()
	if id > 0 {
		s.UpsertAccountSettingsJSON(id, acc.GetSettingsJson())
	}
	now := s.now()
	out, err := ParseQuotaResponse(in, now)
	if err != nil || out.Result.GetErrorType() != pluginv1.QuotaResult_ERROR_TYPE_UNSPECIFIED {
		return out, err
	}
	if out.ResetCreditsCount != nil {
		s.StoreResetCount(ctx, id, *out.ResetCreditsCount)
	}
	if out.Credits != nil {
		s.StoreCredits(ctx, id, *out.Credits)
	}
	cached, _ := s.peekCachedSubscription(ctx, id)
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	credsSub := creds.Subscription()
	sub := Subscription{
		Plan:        cmp.Or(out.ObservedPlanType, credsSub.Plan, cached.Plan),
		ActiveUntil: newerSubscriptionTime(cached.ActiveUntil, credsSub.ActiveUntil),
	}
	if sub.known() {
		sub.VerifiedAt = max(cached.VerifiedAt, credsSub.VerifiedAt, now.Unix())
	}
	s.StoreSubscription(ctx, id, sub)
	s.recordQuotaWindowsAndMaybeReset(ctx, id, out.Result.GetWindows(), now.Unix())
	return out, nil
}

// RefreshUsage asks core to query the account's usage snapshot after a spent reset.
func (s *Service) RefreshUsage(ctx context.Context, id int64) string {
	out, err := pluginsdk.RefreshAccountQuota(ctx, s.host(), id)
	if err != nil {
		s.log().Warn("codex: refresh the usage after a reset", "account_id", id, "error", err.Error())
		if status.Code(err) == codes.Unimplemented {
			return "the core cannot refresh the usage (core 0.3.5 or later needed) / 核心不支持刷新用量（需要核心 0.3.5 及以上）"
		}
		return "the usage could not be refreshed / 用量刷新失败: " + status.Convert(err).Message()
	}
	return out.GetError()
}
