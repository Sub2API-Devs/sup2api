package grokbuild

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	superGrokLimitCents      = 15000.0
	superGrokHeavyLimitCents = 150000.0
)

// usageWithMonthlyBill has grok-hub ask xAI for the monthly bill too.
const usageWithMonthlyBill = subhubclient.HubAccountUsagePath + "?include_monthly=true"

// POST /billing/probe is the billing of one account for its detail tab, with
// the monthly bill: somebody asked to see it. It does not write the quota snapshot (a refresh of the usage does, quota.go).
func (p *Plugin) handleBillingProbe(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	acc, bad := p.accountOf(ctx, req, manifest.AccountsRead)
	if bad != nil {
		return bad, nil
	}
	if err := p.hub.EnsureProxySynced(ctx, acc.GetId()); err != nil {
		return pluginsdk.ErrorResponse(http.StatusConflict, subhubclient.CodeProxySyncRejected, status.Convert(err).Message()), nil
	}
	base, err := p.hubAddress()
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "hub_not_configured", status.Convert(err).Message()), nil
	}
	key, err := accountKey(acc)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "account_not_migrated", status.Convert(err).Message()), nil
	}
	r, err := subhubclient.SendJSON(ctx, p.host(), subhubclient.Request{
		Method: http.MethodGet, URL: base + usageWithMonthlyBill, Bearer: key,
	})
	if bad := subhubclient.MapHTTPFailure(HubIdentity, r, err, key); bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(billingSummary(gjson.ParseBytes(subhubclient.UnwrapData(r.GetBody())))), nil
}

// billingSummary is a usage answer as the billing tab shows it: what xAI's own
// objects say, and for the rest what the hub read of them. The period is the one
// of the credits, never the calendar month of the monthly bill.
func billingSummary(usage gjson.Result) map[string]any {
	out := map[string]any{}
	credits, monthly := xaiConfig(usage.Get("config")), xaiConfig(usage.Get("billing"))
	setMoney(out, usage, map[string]string{
		"weekly_status_code": "weekly_status_code", "monthly_status_code": "monthly_status_code",
		"prepaid_balance_cents": "prepaid_balance_cents",
	})
	setMoney(out, credits, map[string]string{
		"usage_percent": "creditUsagePercent", "prepaid_balance_cents": "prepaidBalance",
		"on_demand_cap": "onDemandCap", "on_demand_used": "onDemandUsed",
	})
	setText(out, credits, map[string]string{
		"period_type": "currentPeriod.type", "period_start": "currentPeriod.start", "period_end": "currentPeriod.end",
	})
	setMoney(out, monthly, map[string]string{
		"monthly_limit_cents": "monthlyLimit", "used_cents": "used", "prepaid_balance_cents": "prepaidBalance",
	})
	setMoney(out, usage, map[string]string{"usage_percent": "usage_percent", "monthly_limit_cents": "monthly_limit_cents", "used_cents": "used_cents"})
	setMoney(out, usage, map[string]string{"used_cents": "monthly_used_cents"})
	setText(out, usage, map[string]string{"plan": "plan", "period_type": "period_type", "period_start": "period_start", "period_end": "period_end"})
	if _, named := out["plan"]; !named {
		setText(out, usage, map[string]string{"plan": "plan_type"})
	}
	if limit, ok := out["monthly_limit_cents"].(float64); ok && out["plan"] == nil {
		switch {
		case math.Abs(limit-superGrokHeavyLimitCents) < 1:
			out["plan"] = "SuperGrok Heavy"
		case math.Abs(limit-superGrokLimitCents) < 1:
			out["plan"] = "SuperGrok"
		}
	}
	return out
}

// setMoney copies the numbers of src at the given paths into out, where it
// has none yet.
func setMoney(out map[string]any, src gjson.Result, paths map[string]string) {
	for name, path := range paths {
		if _, has := out[name]; has {
			continue
		}
		if f, ok := extractGrokMoney(src.Get(path)); ok {
			out[name] = f
		}
	}
}

func setText(out map[string]any, src gjson.Result, paths map[string]string) {
	for name, path := range paths {
		v := src.Get(path)
		if _, has := out[name]; has || v.Type == gjson.Null || v.Type == gjson.JSON {
			continue
		}
		if s := strings.TrimSpace(v.String()); s != "" {
			out[name] = s
		}
	}
}

// extractGrokMoney decodes a number of xAI's billing answers: a proto3 `Cent`
// object (`{"val": 15000}`, or `{}` for 0), a JSON number or a numeric string.
func extractGrokMoney(v gjson.Result) (float64, bool) {
	switch {
	case v.Type == gjson.Number:
		return v.Float(), true
	case v.Type == gjson.String:
		f, err := strconv.ParseFloat(strings.TrimSpace(v.Str), 64)
		return f, err == nil
	case !v.IsObject():
		return 0, false
	}
	for _, k := range []string{"val", "cents", "amount", "value"} {
		if f, ok := extractGrokMoney(v.Get(k)); ok {
			return f, true
		}
	}
	return 0, len(v.Map()) == 0
}
