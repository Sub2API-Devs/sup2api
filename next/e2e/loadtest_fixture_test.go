package e2e

import (
	"os"
	"testing"
)

// TestLoadtestFixture is not a check: with LT_FIXTURE=1 it creates the tenant
// of a deploy/loadtest k6 run (one user with a large balance, a group, one
// anthropic account on the mock and an API key) on the core of E2E_BASE_URL,
// and prints what billing.js and local/run-e2e.sh need. See
// deploy/loadtest/README.md (local run without Docker).
func TestLoadtestFixture(t *testing.T) {
	if os.Getenv("LT_FIXTURE") == "" {
		t.Skip("set LT_FIXTURE=1 to create a load test tenant")
	}
	e := Setup(t)
	tn := e.NewTenant(e.Admin(), TenantOpts{Accounts: 1, Balance: "100000"})
	t.Logf("USER_ID=%d ACCOUNT_ID=%d MODEL=%s API_KEY=%s", tn.User.UserID, tn.Accounts[0].ID, tn.Model, tn.APIKey)
}
