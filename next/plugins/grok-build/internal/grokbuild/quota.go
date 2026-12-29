package grokbuild

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/accountform"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// Credit usage of the account's current billing period (CONTRACTS §159). A
// console refresh asks grok-hub, which passes on what xAI answers: the usage of
// the period and when it ends. A usage back under 100 % lifts the disable a
// used-up account got (automatic_state CLEAR by reason prefix), never an
// administrator's or another reason's.

// maxResetUnix is 9999-12-31T23:59:59Z (the core's bound).
const maxResetUnix = 253402300799

// periodWindowNames are the window keys of the manifest, in its order.
var periodWindowNames = []string{"weekly", "monthly", "daily", "period"}

// periodWindowKey names the window of a period type: "weekly", "monthly",
// "daily" (also as PERIOD_TYPE_WEEKLY and the like), else "period".
func periodWindowKey(typ string) string {
	t := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(typ)), "period_type_")
	switch t {
	case "weekly", "monthly", "daily":
		return t
	}
	return "period"
}

// BuildQuotaRequest implements pluginsdk.QuotaReader.
func (p *Plugin) BuildQuotaRequest(_ context.Context, in *pluginv1.BuildQuotaRequestRequest) (*pluginv1.BuildQuotaRequestResponse, error) {
	base, headers, err := p.hubCall(in.GetAccount(), false)
	if err != nil {
		return nil, err
	}
	return &pluginv1.BuildQuotaRequestResponse{Method: http.MethodGet, Url: base + subhubclient.HubAccountUsagePath, Headers: headers}, nil
}

// ParseQuotaResponse implements pluginsdk.QuotaReader. 401 and 403, of the
// hub or of xAI behind it, are AUTH_REJECTED, every other failure TRANSIENT:
// the core records it and never touches the account for it.
func (p *Plugin) ParseQuotaResponse(_ context.Context, in *pluginv1.ParseQuotaResponseRequest) (*pluginv1.QuotaResult, error) {
	creds, _, _ := accountform.DecodeAccount(in.GetAccount())
	st := in.GetStatus()
	if st < 200 || st > 299 {
		msg := subhubclient.DescribeFailure(HubIdentity, &pluginv1.ExecutionHTTPResponse{
			Status: st, Body: in.GetBody(), TransportError: in.GetTransportError(),
		}, nil, creds.Str(keyField))
		return quotaError(int64(st), msg), nil
	}
	data := gjson.ParseBytes(subhubclient.UnwrapData(in.GetBody()))
	// Without the credits, the answer has the calendar month alone: not the
	// window the account waits for.
	if weekly := data.Get("weekly_status_code").Int(); weekly != 0 && (weekly < 200 || weekly > 299) {
		return quotaError(weekly, "xAI did not report the credits / xAI 未返回额度信息（HTTP "+strconv.FormatInt(weekly, 10)+"）"), nil
	}
	cp, ok := readCreditPeriod(data)
	if !ok {
		return quotaError(0, "the usage answer of Grok Hub is unreadable / 无法解析 Grok Hub 的额度响应"), nil
	}
	w := &pluginv1.QuotaWindow{Key: cp.key, Utilization: cp.percent, UtilizationUnknown: !cp.hasPercent}
	if !cp.end.IsZero() {
		w.ResetsAtUnix = cp.end.Unix()
	}
	res := &pluginv1.QuotaResult{Windows: append([]*pluginv1.QuotaWindow{w}, placeholderWindows(cp.key)...)}
	if cp.hasPercent && cp.percent < 100 {
		res.AutomaticState = &pluginv1.AccountAutomaticState{
			Action: pluginv1.AccountAutomaticState_ACTION_CLEAR, ClearReasonPrefix: subhubclient.ReasonAccountQuota,
		}
	}
	return res, nil
}

func quotaError(st int64, msg string) *pluginv1.QuotaResult {
	t := pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT
	if st == http.StatusUnauthorized || st == http.StatusForbidden {
		t = pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED
	}
	return &pluginv1.QuotaResult{ErrorType: t, ErrorMessage: textutil.Clip(msg, 500)}
}

// placeholderWindows are the period keys other than key, as placeholders. The
// core merges a query's windows into the snapshot by key and a placeholder
// only replaces a key the snapshot already has (CONTRACTS §159.7): a period
// type that changed leaves no stale value.
func placeholderWindows(key string) []*pluginv1.QuotaWindow {
	var out []*pluginv1.QuotaWindow
	for _, k := range periodWindowNames {
		if k != key {
			out = append(out, &pluginv1.QuotaWindow{Key: k, UtilizationUnknown: true})
		}
	}
	return out
}

// creditPeriod is the usage of the current period.
type creditPeriod struct {
	key        string
	percent    float64
	hasPercent bool
	end        time.Time
}

// readCreditPeriod reads the period of a usage answer: from xAI's credits
// object, else from what the hub read of it. ok is false when neither says
// anything.
func readCreditPeriod(usage gjson.Result) (creditPeriod, bool) {
	credits := xaiConfig(usage.Get("config"))
	percent, end := credits.Get("creditUsagePercent"), credits.Get("currentPeriod.end")
	if !percent.Exists() {
		percent = usage.Get("usage_percent")
	}
	if !end.Exists() {
		end = usage.Get("period_end")
	}
	typ := cmp.Or(credits.Get("currentPeriod.type").String(), usage.Get("period_type").String(), usage.Get("quota_window_key").String())
	out := creditPeriod{key: periodWindowKey(typ)}
	if v, ok := extractGrokMoney(percent); ok && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
		out.percent, out.hasPercent = v, true
	}
	out.end, _ = parseResetTime(end)
	return out, out.hasPercent || !out.end.IsZero() || typ != ""
}

// xaiConfig is the config object of an xAI billing answer, given the object or
// the answer around it.
func xaiConfig(v gjson.Result) gjson.Result {
	if inner := v.Get("config"); inner.IsObject() {
		return inner
	}
	return v
}

// parseResetTime reads a time as xAI writes it: RFC 3339, a date (its
// midnight UTC), or Unix seconds (milliseconds above 1e11) as a number or a
// numeric string.
func parseResetTime(v gjson.Result) (time.Time, bool) {
	s := strings.TrimSpace(v.String())
	if v.Type != gjson.Number && v.Type != gjson.String || s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	secs, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(secs) || secs <= 0 {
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
