package grok

import (
	"cmp"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// Paths of the billing endpoints below an account's base URL. The official client only asks for the credits.
const (
	BillingCreditsPath = "/billing?format=credits"
	BillingMonthlyPath = "/billing"
)

const maxUnixTime = 253402300799 // 9999-12-31T23:59:59Z

// plansByMonthlyLimit names the plans, which the API only shows as their monthly limit in cents.
var plansByMonthlyLimit = map[int64]string{15000: "SuperGrok", 150000: "SuperGrok Heavy"}

// Billing merges the answers of both billing endpoints. Fields the upstream did not report are nil or empty.
type Billing struct {
	Config            json.RawMessage `json:"config"`            // xAI's own config object of the current period
	Monthly           json.RawMessage `json:"billing,omitempty"` // and of the month
	WeeklyStatusCode  int             `json:"weekly_status_code"`
	MonthlyStatusCode int             `json:"monthly_status_code,omitempty"` // absent when the month was not asked for
	Plan              string          `json:"plan"`
	UsagePercent      *float64        `json:"usage_percent"`
	QuotaWindowKey    string          `json:"quota_window_key"`
	MonthlyLimitCents *int64          `json:"monthly_limit_cents"`
	UsedCents         *int64          `json:"used_cents"`
	PrepaidBalance    *int64          `json:"prepaid_balance"`
	PeriodType        string          `json:"period_type"`
	PeriodStart       *time.Time      `json:"period_start"`
	PeriodEnd         *time.Time      `json:"period_end"`
	// The month's own period says nothing about when a quota resets.
	MonthlyPeriodStart *time.Time `json:"monthly_period_start,omitempty"`
	MonthlyPeriodEnd   *time.Time `json:"monthly_period_end,omitempty"`
	// The same values under the names the accounts use.
	PlanType            string `json:"plan_type"`
	MonthlyUsedCents    *int64 `json:"monthly_used_cents"`
	PrepaidBalanceCents *int64 `json:"prepaid_balance_cents"`
}

// BillingAnswer is one answer of a billing endpoint; Status 0 means there was none.
type BillingAnswer struct {
	Status int
	Body   []byte
}

func (a BillingAnswer) config() gjson.Result {
	if a.Status/100 != 2 || !gjson.ValidBytes(a.Body) {
		return gjson.Result{}
	}
	return gjson.GetBytes(a.Body, "config")
}

// tier is the name of the subscription, which the official client reads next to the config when it is there.
func (a BillingAnswer) tier() string {
	if !a.Readable() {
		return ""
	}
	return strings.TrimSpace(gjson.GetBytes(a.Body, "subscription_tier").String())
}

// Readable reports whether the answer carries billing data.
func (a BillingAnswer) Readable() bool { return a.config().IsObject() }

// MergeBilling combines the current-period and the monthly answer; what both report comes from the first. The monthly
// one is the zero BillingAnswer when it was not asked for.
// The period is the first one's alone: a missing one must not turn into the end of the month.
func MergeBilling(credits, monthly BillingAnswer) Billing {
	c, m := credits.config(), monthly.config()
	b := Billing{
		WeeklyStatusCode:   credits.Status,
		MonthlyStatusCode:  monthly.Status,
		MonthlyLimitCents:  cents(m.Get("monthlyLimit")),
		UsedCents:          cents(m.Get("used")),
		PrepaidBalance:     cmp.Or(cents(c.Get("prepaidBalance")), cents(m.Get("prepaidBalance"))),
		PeriodType:         periodType(c.Get("currentPeriod.type").String()),
		PeriodStart:        timePtr(c.Get("currentPeriod.start")),
		PeriodEnd:          timePtr(c.Get("currentPeriod.end")),
		MonthlyPeriodStart: timePtr(m.Get("billingPeriodStart")),
		MonthlyPeriodEnd:   timePtr(m.Get("billingPeriodEnd")),
	}
	if v, ok := money(c.Get("creditUsagePercent")); ok && v >= 0 {
		b.UsagePercent = &v
	}
	// The credits may repeat the monthly limit, a field xAI calls deprecated there.
	if limit := cmp.Or(b.MonthlyLimitCents, cents(c.Get("monthlyLimit"))); limit != nil {
		b.Plan = plansByMonthlyLimit[*limit]
	}
	b.Plan = cmp.Or(b.Plan, credits.tier())
	if b.PeriodType != "" || b.UsagePercent != nil {
		b.QuotaWindowKey = cmp.Or(b.PeriodType, "period")
	}
	if c.IsObject() {
		b.Config = json.RawMessage(c.Raw)
	}
	if m.IsObject() {
		b.Monthly = json.RawMessage(m.Raw)
	}
	b.PlanType, b.MonthlyUsedCents, b.PrepaidBalanceCents = b.Plan, b.UsedCents, b.PrepaidBalance
	return b
}

// periodType names a window: weekly, monthly, daily, or period for one we do not know. Without a type it is "".
func periodType(raw string) string {
	raw = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "period_type_")
	switch raw {
	case "", "weekly", "monthly", "daily":
		return raw
	}
	return "period"
}

// money reads an amount: a number, a numeric string, or a protobuf Cent object, which is {} when it is zero.
func money(v gjson.Result) (float64, bool) {
	switch {
	case v.Type == gjson.Number:
		return v.Num, !math.IsInf(v.Num, 0)
	case v.Type == gjson.String:
		f, err := strconv.ParseFloat(strings.TrimSpace(v.Str), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case !v.IsObject():
		return 0, false
	}
	for _, field := range []string{"val", "cents", "amount", "value"} {
		if inner := v.Get(field); inner.Exists() && !inner.IsObject() {
			return money(inner)
		}
	}
	return 0, len(v.Map()) == 0
}

func cents(v gjson.Result) *int64 {
	f, ok := money(v)
	if !ok || math.Abs(f) > 1e15 {
		return nil
	}
	n := int64(math.Round(f))
	return &n
}

func timePtr(v gjson.Result) *time.Time {
	if t := parseTime(v); !t.IsZero() {
		return &t
	}
	return nil
}

// parseTime reads RFC 3339, a date, or Unix seconds or milliseconds; anything else gives the zero time.
func parseTime(v gjson.Result) time.Time {
	var sec float64
	switch v.Type {
	case gjson.Number:
		sec = v.Num
	case gjson.String:
		s := strings.TrimSpace(v.Str)
		for _, layout := range []string{time.RFC3339Nano, time.DateOnly} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC()
			}
		}
		sec, _ = strconv.ParseFloat(s, 64)
	}
	if sec > 1e11 {
		sec /= 1000
	}
	if !(sec > 0 && sec <= maxUnixTime) {
		return time.Time{}
	}
	return time.Unix(int64(sec), 0).UTC()
}

// BillingFailure classifies a failed billing answer. Content rules do not apply to a billing query, so a refusal that is
// no verdict on the account is a gateway error.
func BillingFailure(f Failure) (*hubcore.HubError, Effect) {
	e, effect := Classify(f)
	if effect == EffectNone {
		e.HTTPStatus, e.Type, e.Code, e.Param = http.StatusBadGateway, hubcore.TypeUpstream, hubcore.CodeUpstreamBadGateway, ""
	}
	return e, effect
}
