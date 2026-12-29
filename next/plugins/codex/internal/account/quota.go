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

const (
	// AutoLimitClearPrefix matches all automatic rate/spend/quota/token disables set by this plugin
	// while leaving administrative disables and 403 workspace blocks untouched.
	AutoLimitClearPrefix = "Codex "

	HeaderHubRemoteAccountID   = "X-Codex-Hub-Remote-Account-Id"
	HeaderHubPlanType          = "X-Codex-Hub-Plan-Type"
	HeaderHubSubscriptionUntil = "X-Codex-Hub-Subscription-Active-Until"
	HeaderHubSubscriptionClear = "X-Codex-Hub-Subscription-Cleared"
	HeaderHubTokenExpiresAt    = "X-Codex-Hub-Token-Expires-At"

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

// QuotaHeadersFromManifest extracts Codex quota headers from manifest.json.
func QuotaHeadersFromManifest(manifestJSON []byte) ([]manifest.QuotaHeader, error) {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		return nil, fmt.Errorf("codex: read the manifest: %w", err)
	}
	for _, t := range m.AccountTypes {
		if KnownAccountType(t.ID) && t.Quota != nil && len(t.Quota.Headers) > 0 {
			return t.Quota.Headers, nil
		}
	}
	return nil, errors.New("codex: the manifest declares no codex quota headers")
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

// LiftUsageLimit constructs the AccountAutomaticState clear action scoped to
// AutoLimitClearPrefix ("Codex ") so usage, spend, and quota limits and rejected authorizations
// clear once the usage can be read and is recovered, while administrative disables, bans,
// verifications, and workspace blocks remain intact.
func LiftUsageLimit() *pluginv1.AccountAutomaticState {
	return &pluginv1.AccountAutomaticState{
		Action:            pluginv1.AccountAutomaticState_ACTION_CLEAR,
		ClearReasonPrefix: AutoLimitClearPrefix,
	}
}

// BuildQuotaRequest builds GET <hubBase>/api/v1/account/usage for acc.
func BuildQuotaRequest(
	in *pluginv1.BuildQuotaRequestRequest,
	settings *persona.Settings,
) (*pluginv1.BuildQuotaRequestResponse, error) {
	acc := in.GetAccount()
	if !KnownAccountType(acc.GetType()) {
		return nil, status.Errorf(codes.InvalidArgument, "unknown account type %q", acc.GetType())
	}
	c, err := AccountCredentials(acc)
	if err != nil {
		return nil, err
	}
	hubBase, err := ResolveHubBaseURL(settings)
	if err != nil {
		return nil, err
	}
	return &pluginv1.BuildQuotaRequestResponse{
		Method: http.MethodGet,
		Url:    hubBase + subhubclient.HubAccountUsagePath,
		Headers: map[string]string{
			"authorization": "Bearer " + c.AccountAPIKey,
			"accept":        "application/json",
		},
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

// ParseQuotaResponse parses GET <hub>/api/v1/account/usage into a pure QuotaOutcome.
func ParseQuotaResponse(in *pluginv1.ParseQuotaResponseRequest, now time.Time) (QuotaOutcome, error) {
	c, _ := ParseCredentials(in.GetAccount().GetCredentialsJson())
	st := in.GetStatus()
	switch {
	case st == 0:
		return QuotaOutcome{
			Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "cannot reach the usage endpoint / 无法连接用量接口: "+snippetText(in.GetTransportError(), c.AccountAPIKey)),
		}, nil
	case st == http.StatusUnauthorized || st == http.StatusForbidden || (st == http.StatusConflict && isAuthRejectedCode(in.GetBody())):
		return QuotaOutcome{
			Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED, usageStatusMessage(st, in.GetBody(), c.AccountAPIKey)),
		}, nil
	case st < 200 || st > 299:
		return QuotaOutcome{
			Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, usageStatusMessage(st, in.GetBody(), c.AccountAPIKey)),
		}, nil
	}

	rawBody := unwrapUsageBytes(in.GetBody())
	var u usageResponse
	if err := json.Unmarshal(rawBody, &u); err != nil {
		msg := subhubclient.RedactSecrets(err.Error(), c.AccountAPIKey)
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

func unwrapUsageBytes(body []byte) []byte {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return body
	}
	root := gjson.ParseBytes(body)
	if !root.Get("rate_limit").Exists() && !root.Get("plan_type").Exists() {
		if d := root.Get("data"); d.IsObject() {
			return []byte(d.Raw)
		}
	}
	return body
}

// ParseAndCacheQuotaResponse parses a quota response and, on 2xx success, caches
// reset-credit counts, Credits balance snapshots, verified plan metadata, and
// checks whether a full 7d window qualifies for automatic reset.
func (s *Service) ParseAndCacheQuotaResponse(ctx context.Context, in *pluginv1.ParseQuotaResponseRequest) (QuotaOutcome, error) {
	acc := in.GetAccount()
	id := acc.GetId()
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
	hdrs := in.GetHeaders()
	if remID, errRem := strconv.ParseInt(codexprim.LookupHeaderCI(hdrs, HeaderHubRemoteAccountID), 10, 64); errRem == nil && remID > 0 {
		s.StoreHubBinding(ctx, id, remID, creds.AccountAPIKey)
	}
	sub := mergeQuotaSubscription(hdrs, out.ObservedPlanType, creds.Subscription(), cached, now)
	s.StoreSubscription(ctx, id, sub)
	s.recordQuotaWindows(id, out.Result.GetWindows(), now.Unix())
	return out, nil
}

func mergeQuotaSubscription(hdrs map[string]string, observedPlan string, credsSub, cached Subscription, now time.Time) Subscription {
	hdrPlan := codexprim.NormalizePlanType(codexprim.LookupHeaderCI(hdrs, HeaderHubPlanType))
	hdrUntil := NormalizeSubscriptionTime(codexprim.LookupHeaderCI(hdrs, HeaderHubSubscriptionUntil))
	hdrCleared := codexprim.LookupHeaderCI(hdrs, HeaderHubSubscriptionClear)
	subCleared := hdrCleared == "1" || strings.EqualFold(hdrCleared, "true")
	hdrExpMs, hasHdrExp := parseTimestampStringMillis(codexprim.LookupHeaderCI(hdrs, HeaderHubTokenExpiresAt))

	plan := cmp.Or(hdrPlan, observedPlan, credsSub.Plan, cached.Plan)
	activeUntil := newerSubscriptionTime(cached.ActiveUntil, credsSub.ActiveUntil)
	if hdrUntil != "" {
		activeUntil = hdrUntil
	}
	if plan == "free" || subCleared {
		activeUntil = ""
	}
	expAt := max(cached.ExpiresAt, credsSub.ExpiresAt)
	if hasHdrExp {
		expAt = hdrExpMs
	}
	sub := Subscription{Plan: plan, ActiveUntil: activeUntil, ExpiresAt: expAt}
	if sub.known() {
		sub.VerifiedAt = max(cached.VerifiedAt, credsSub.VerifiedAt, now.Unix())
	}
	return sub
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
