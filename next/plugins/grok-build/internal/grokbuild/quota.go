package grokbuild

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

// Credit usage of the account's current billing period
// (docs/PLUGIN-GROK-BUILD.md §6, CONTRACTS §159).
//
// A console force refresh asks GET <base>/billing?format=credits (quota.query
// without autoRefresh: never on a timer). The plugin only describes the
// request; the core sends it like every request of the account, through the
// plugin's sub2api-grok-cli transport bridge (clitransport, CONTRACTS §143):
// the core's Go transport never reaches xAI.
//
// The answer's config.creditUsagePercent is the window's utilization and
// config.currentPeriod.end its reset; the window is keyed by the period type
// (weekly, monthly, daily, else period). The period end is also kept in the
// plugin KV so that ClassifyError can hold a used-up account until the period
// ends. A usage back under 100 % lifts the hold (automatic_state CLEAR with
// clear_reason_prefix usageLimitReason): only that one, never an
// administrator's disable or another reason's.

const (
	// billingCreditsPath is the weekly / current-period credits endpoint
	// under the account's base URL (official grok-build `billing`).
	billingCreditsPath = "/billing?format=credits"
	// usageLimitReason starts the reason of every hold of a used-up account
	// (402, 403 spending limit, 429 out of credits); the CLEAR of a recovered
	// usage names it as its prefix.
	usageLimitReason = "Grok usage limit reached"
	// maxUsageLimitHold bounds how long a used-up account is held.
	maxUsageLimitHold = 31 * 24 * time.Hour
	// kvPeriodKeys is the KV namespace of the window keys a query reported
	// for an account (comma-separated), keyed by account id.
	kvPeriodKeys = "period_keys"
	// periodKeysTTL keeps the reported keys a year after the last query.
	periodKeysTTL = 366 * 24 * time.Hour
	// kvPeriodEnd is the KV namespace of the accounts' last known period
	// end (Unix seconds), keyed by account id.
	kvPeriodEnd = "period_end"
	// maxResetUnix is 9999-12-31T23:59:59Z (the core's bound).
	maxResetUnix = 253402300799
)

// periodWindowKeys are the window keys manifest.json labels, by period type.
var periodWindowKeys = map[string]string{"weekly": "weekly", "monthly": "monthly", "daily": "daily"}

// periodWindowNames are all the window keys a query reports.
var periodWindowNames = map[string]struct{}{"weekly": {}, "monthly": {}, "daily": {}, "period": {}}

// periodWindowKey names the window of a currentPeriod.type: "weekly",
// "monthly", "daily" (also as PERIOD_TYPE_WEEKLY and the like), else
// "period".
func periodWindowKey(typ string) string {
	t := strings.ToLower(strings.TrimSpace(typ))
	t = strings.TrimPrefix(t, "period_type_")
	if k, ok := periodWindowKeys[t]; ok {
		return k
	}
	return "period"
}

// billingHeaders are the headers of a /billing request (as the official
// client): the account's identity headers and x-userid.
func (p *Plugin) billingHeaders(c credentials, target string) map[string]string {
	h := p.buildHeaders(c, target, "application/json", "")
	if c.UserID != "" && paramoverride.ValidHeaderValue(c.UserID) {
		h["x-userid"] = c.UserID
	}
	return h
}

// BuildQuotaRequest implements pluginsdk.QuotaReader: GET
// <base>/billing?format=credits with the account's headers, the same request
// as the billing tab's probe.
func (p *Plugin) BuildQuotaRequest(_ context.Context, in *pluginv1.BuildQuotaRequestRequest) (*pluginv1.BuildQuotaRequestResponse, error) {
	c, err := accountCredentials(in.GetAccount())
	if err != nil {
		return nil, err
	}
	target := joinBasePath(p.resolveBaseURL(c), billingCreditsPath)
	return &pluginv1.BuildQuotaRequestResponse{Method: http.MethodGet, Url: target, Headers: p.billingHeaders(c, target)}, nil
}

// creditPeriod is what a /billing?format=credits answer says about the
// current period.
type creditPeriod struct {
	key        string
	percent    float64
	hasPercent bool
	end        time.Time
}

// readCreditPeriod reads config.creditUsagePercent and config.currentPeriod
// of a credits answer; ok is false when the body has no config object.
func readCreditPeriod(body []byte) (creditPeriod, bool) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return creditPeriod{}, false
	}
	cfg := gjson.GetBytes(body, "config")
	if !cfg.IsObject() {
		return creditPeriod{}, false
	}
	out := creditPeriod{key: periodWindowKey(cfg.Get("currentPeriod.type").String())}
	if v, ok := extractGrokMoney(cfg.Get("creditUsagePercent")); ok && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
		out.percent, out.hasPercent = v, true
	}
	out.end, _ = parseResetTime(cfg.Get("currentPeriod.end"))
	return out, true
}

// parseResetTime reads a time as xAI writes it: RFC 3339, a date
// (2006-01-02, its midnight UTC), or Unix seconds (milliseconds above 1e11)
// as a number or a numeric string.
func parseResetTime(v gjson.Result) (time.Time, bool) {
	var secs float64
	switch v.Type {
	case gjson.Number:
		secs = v.Float()
	case gjson.String:
		s := strings.TrimSpace(v.String())
		if s == "" {
			return time.Time{}, false
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC(), true
		}
		if t, err := time.Parse(time.DateOnly, s); err == nil {
			return t.UTC(), true
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return time.Time{}, false
		}
		secs = f
	default:
		return time.Time{}, false
	}
	if math.IsNaN(secs) || math.IsInf(secs, 0) || secs <= 0 {
		return time.Time{}, false
	}
	if secs > 1e11 {
		secs /= 1000
	}
	if secs > maxResetUnix {
		return time.Time{}, false
	}
	return time.Unix(int64(secs), 0).UTC(), true
}

// ParseQuotaResponse implements pluginsdk.QuotaReader. 401/403 are
// AUTH_REJECTED, every other failure TRANSIENT: the core records it on the
// snapshot and never touches the account for it. A readable answer gives one
// window (creditUsagePercent, reset at currentPeriod.end), remembers the
// period end for ClassifyError, and lifts the usage-limit hold when the usage
// is under 100 %.
func (p *Plugin) ParseQuotaResponse(ctx context.Context, in *pluginv1.ParseQuotaResponseRequest) (*pluginv1.QuotaResult, error) {
	token := ""
	if c, err := decodeAccountConfig(in.GetAccount()); err == nil {
		token = c.AccessToken
	}
	st := in.GetStatus()
	switch {
	case st == 0:
		return quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "cannot reach the billing endpoint / 无法连接额度接口: "+redact(in.GetTransportError(), token)), nil
	case st == http.StatusUnauthorized || st == http.StatusForbidden:
		return quotaError(pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED, billingStatusMessage(st, in.GetBody(), token)), nil
	case st < 200 || st > 299:
		return quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, billingStatusMessage(st, in.GetBody(), token)), nil
	}
	cp, ok := readCreditPeriod(in.GetBody())
	if !ok {
		return quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "unreadable billing response / 无法解析额度响应: "+redact(string(in.GetBody()), token)), nil
	}
	now := p.currentTime()
	w := &pluginv1.QuotaWindow{Key: cp.key, Utilization: cp.percent, UtilizationUnknown: !cp.hasPercent}
	if !cp.end.IsZero() {
		w.ResetsAtUnix = cp.end.Unix()
		p.storePeriodEnd(ctx, in.GetAccount().GetId(), cp.end, now)
	}
	res := &pluginv1.QuotaResult{Windows: append([]*pluginv1.QuotaWindow{w}, p.stalePeriodWindows(ctx, in.GetAccount().GetId(), cp.key)...)}
	// The credits are back under the limit (a new period, or a top-up): the
	// core lifts the hold ClassifyError set with usageLimitReason, and only
	// that one, once it stored the window (CONTRACTS §159.5).
	if cp.hasPercent && cp.percent < 100 {
		res.AutomaticState = &pluginv1.AccountAutomaticState{Action: pluginv1.AccountAutomaticState_ACTION_CLEAR, ClearReasonPrefix: usageLimitReason}
	}
	return res, nil
}

var _ pluginsdk.QuotaReader = (*Plugin)(nil)

func quotaError(t pluginv1.QuotaResult_ErrorType, msg string) *pluginv1.QuotaResult {
	return &pluginv1.QuotaResult{ErrorType: t, ErrorMessage: textutil.Clip(msg, 500)}
}

func billingStatusMessage(st int32, body []byte, token string) string {
	return fmt.Sprintf("billing endpoint status %d / 额度接口返回状态 %d: %s", st, st, redact(string(body), token))
}

// redact clips s and hides the account's token in it.
func redact(s, token string) string {
	if token != "" {
		s = strings.ReplaceAll(s, token, "[redacted]")
	}
	return textutil.Clip(strings.TrimSpace(s), 300)
}

// ---------------------------------------------------------------- period end

func periodEndKey(id int64) string { return strconv.FormatInt(id, 10) }

// storePeriodEnd remembers the account's period end until it passes (at most
// maxUsageLimitHold). A past end, an unknown account or a KV failure stores
// nothing; a failure is only logged.
func (p *Plugin) storePeriodEnd(ctx context.Context, id int64, end, now time.Time) {
	ttl := end.Sub(now)
	if id <= 0 || p.host == nil || ttl < time.Second {
		return
	}
	ttl = min(ttl, maxUsageLimitHold)
	if err := p.host.KV().Set(ctx, kvPeriodEnd, periodEndKey(id), []byte(strconv.FormatInt(end.Unix(), 10)), ttl); err != nil {
		p.log.Warn("grok: remember the billing period end", "account_id", id, "error", err.Error())
	}
}

// storedPeriodEnd is the account's remembered period end when it is still
// ahead of now.
func (p *Plugin) storedPeriodEnd(ctx context.Context, id int64, now time.Time) (time.Time, bool) {
	if id <= 0 || p.host == nil {
		return time.Time{}, false
	}
	v, found, err := p.host.KV().Get(ctx, kvPeriodEnd, periodEndKey(id))
	if err != nil {
		p.log.Warn("grok: read the billing period end", "account_id", id, "error", err.Error())
		return time.Time{}, false
	}
	if !found {
		return time.Time{}, false
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64)
	if err != nil || secs <= 0 || secs > maxResetUnix {
		return time.Time{}, false
	}
	t := time.Unix(secs, 0).UTC()
	return t, t.After(now)
}

// ---------------------------------------------------------------- stale windows

// stalePeriodWindows marks utilization_unknown the window keys an earlier
// query of the account reported and this one (key) does not: the core merges
// a query's windows into the snapshot by key (CONTRACTS §44.1), so a period
// type that changed (weekly -> monthly) would otherwise keep its last value,
// a 100 % included. The plugin cannot read the snapshot, so it remembers the
// keys it reported in the KV; only those are sent, never all four labels, so
// an account shows no window it never had. A KV failure only loses the
// cleanup (logged).
func (p *Plugin) stalePeriodWindows(ctx context.Context, id int64, key string) []*pluginv1.QuotaWindow {
	if id <= 0 || p.host == nil {
		return nil
	}
	kv := p.host.KV()
	v, _, err := kv.Get(ctx, kvPeriodKeys, periodEndKey(id))
	if err != nil {
		p.log.Warn("grok: read the reported window keys", "account_id", id, "error", err.Error())
		return nil
	}
	var out []*pluginv1.QuotaWindow
	keys := []string{key}
	for _, k := range strings.Split(string(v), ",") {
		if _, known := periodWindowNames[k]; !known || slices.Contains(keys, k) {
			continue
		}
		keys = append(keys, k)
		out = append(out, &pluginv1.QuotaWindow{Key: k, UtilizationUnknown: true})
	}
	if err := kv.Set(ctx, kvPeriodKeys, periodEndKey(id), []byte(strings.Join(keys, ",")), periodKeysTTL); err != nil {
		p.log.Warn("grok: remember the reported window keys", "account_id", id, "error", err.Error())
	}
	return out
}
