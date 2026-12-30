package engine

import (
	"net/http"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
)

const (
	creditsURI = "/v1" + grok.BillingCreditsPath
	monthlyURI = "/v1" + grok.BillingMonthlyPath
)

func wantCents(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil || *got != want {
		t.Errorf("%s = %v, want %d", name, got, want)
	}
}

func TestUsageQueriesAskLikeTheOfficialClient(t *testing.T) {
	e := newEnv(t)
	acc := e.account(t, "", 6*time.Hour)
	e.on(creditsURI, canned{status: 200, body: `{"config":{"currentPeriod":{"type":"USAGE_PERIOD_TYPE_WEEKLY","end":"2099-01-08T00:00:00Z"},"creditUsagePercent":12.5,"prepaidBalance":{"val":300}}}`})
	e.on(monthlyURI, canned{status: 200, body: `{"config":{"monthlyLimit":{"val":15000},"used":{"val":1200}}}`})

	b, err := e.QueryBilling(t.Context(), acc)
	must(t, err)
	if got := paths(e.taken()); got != creditsURI {
		t.Errorf("requests = %q, want only %s", got, creditsURI)
	}
	if b.UsagePercent == nil || *b.UsagePercent != 12.5 || b.MonthlyLimitCents != nil || b.MonthlyStatusCode != 0 {
		t.Errorf("billing = %+v", b)
	}

	b, err = e.QueryBillingWithMonthly(t.Context(), e.load(t, acc.ID), true)
	must(t, err)
	if calls := e.taken(); len(calls) != 2 || b.MonthlyStatusCode != 200 || b.Plan != "SuperGrok" {
		t.Errorf("requests = %q, billing %+v", paths(calls), b)
	}
	wantCents(t, "limit", b.MonthlyLimitCents, 15000)

	// The next plain query keeps and reports what the monthly bill said.
	b, err = e.QueryBilling(t.Context(), e.load(t, acc.ID))
	must(t, err)
	if got := paths(e.taken()); got != creditsURI {
		t.Errorf("requests = %q", got)
	}
	wantCents(t, "reported limit", b.MonthlyLimitCents, 15000)
	wantCents(t, "reported use", b.UsedCents, 1200)
	wantCents(t, "reported use", b.MonthlyUsedCents, 1200)
	saved := e.load(t, acc.ID)
	wantCents(t, "saved limit", saved.MonthlyLimitCents, 15000)
	wantCents(t, "saved use", saved.MonthlyUsedCents, 1200)
	if b.Plan != "SuperGrok" || b.PlanType != "SuperGrok" || saved.PlanType != "SuperGrok" {
		t.Errorf("plan = %q, saved %q", b.Plan, saved.PlanType)
	}

	// A monthly bill that cannot be read costs nothing either.
	e.on(monthlyURI, canned{status: 500, body: `{}`})
	b, err = e.QueryBillingWithMonthly(t.Context(), saved, true)
	must(t, err)
	wantCents(t, "limit after a failure", b.MonthlyLimitCents, 15000)
	wantCents(t, "saved limit after a failure", e.load(t, acc.ID).MonthlyLimitCents, 15000)

	// Without the credits a plain query fails, and asks nothing else.
	e.taken()
	e.on(creditsURI, canned{status: http.StatusServiceUnavailable, body: `{}`})
	if _, err = e.QueryBilling(t.Context(), saved); err == nil {
		t.Error("a failed query has no error")
	}
	if got := paths(e.taken()); got != creditsURI {
		t.Errorf("requests = %q", got)
	}
}
