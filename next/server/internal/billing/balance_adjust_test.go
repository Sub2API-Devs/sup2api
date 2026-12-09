package billing

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// adjust posts an adjustment of target as admin with the Idempotency-Key
// key ("" sends none).
func (e *env) adjust(admin, target int64, key string, body map[string]any) (int, map[string]any) {
	e.t.Helper()
	var headers []string
	if key != "" {
		headers = []string{"Idempotency-Key", key}
	}
	return e.call(admin, "POST", "/users/"+itoa(target)+"/balance/adjust", body, headers...)
}

func (e *env) balanceOf(user int64) decimal.Decimal {
	e.t.Helper()
	var b decimal.Decimal
	require.NoError(e.t, e.db.SQL.QueryRowContext(context.Background(),
		`SELECT COALESCE((SELECT balance FROM user_balances WHERE user_id = $1), 0)`, user).Scan(&b))
	return b
}

// An adjustment states its reason (note: required after trimming, at most
// 200 characters) and carries an Idempotency-Key of at most 64 characters
// (security audit L-3, I-8): without them nothing is written.
func TestAdjustBalanceRequiresNoteAndKey(t *testing.T) {
	e := newEnv(t)
	admin, u := e.user("admin@example.com"), e.user("user@example.com")
	for _, c := range []struct {
		name, note, field, code string
	}{
		{"no note", "", "note", "required"},
		{"blank note", " \t\n ", "note", "required"},
		{"note too long", strings.Repeat("理", adjustNoteMax+1), "note", "too_long"},
	} {
		status, resp := e.adjust(admin, u, "k-"+c.code, map[string]any{"amount": "1", "credit": true, "note": c.note})
		require.Equal(t, 400, status, c.name)
		field, _ := fieldError(t, resp)
		require.Equal(t, c.field, field, c.name)
		fields := resp["error"].(map[string]any)["details"].(map[string]any)["fields"].([]any)
		require.Equal(t, c.code, fields[0].(map[string]any)["code"], c.name)
	}
	for _, c := range []struct{ name, key string }{
		{"no key", ""},
		{"blank key", "   "},
		{"key too long", strings.Repeat("k", adjustKeyMax+1)},
	} {
		status, resp := e.adjust(admin, u, c.key, map[string]any{"amount": "1", "credit": true, "note": "ok"})
		require.Equal(t, 400, status, c.name)
		require.Equal(t, "invalid_argument", errCode(resp), c.name)
		require.Contains(t, resp["error"].(map[string]any)["message"], "Idempotency-Key", c.name)
	}
	require.Zero(t, e.count(`SELECT count(*) FROM balance_ledger`))

	// At the limits it goes through; the stored note is trimmed, and the
	// longest key with the largest ids fits the ledger's 150.
	note := strings.Repeat("理", adjustNoteMax)
	status, resp := e.adjust(admin, u, strings.Repeat("k", adjustKeyMax), map[string]any{"amount": "1", "credit": true, "note": "  " + note + "  "})
	require.Equal(t, 200, status, "%v", resp)
	var stored string
	require.NoError(t, e.db.SQL.QueryRow(`SELECT note FROM balance_ledger`).Scan(&stored))
	require.Equal(t, note, stored)
	ch := core.LedgerChange{UserID: 1, Amount: decimal.NewFromInt(1), Kind: core.LedgerKindAdminAdjust,
		IdempotencyKey: "admin_adjust:9223372036854775807:9223372036854775807:" + strings.Repeat("k", adjustKeyMax)}
	require.NoError(t, validateChange(&ch))
}

// Each adjustment writes one audit row in its transaction: operator,
// target, amount, direction, note and the client's address. A retry
// answered as the duplicate writes none.
func TestAdjustBalanceAudited(t *testing.T) {
	e := newEnv(t)
	admin, u := e.user("admin@example.com"), e.user("user@example.com")
	for range 2 {
		status, resp := e.adjust(admin, u, "credit-1", map[string]any{"amount": "12.5", "credit": true, "note": " goodwill "})
		require.Equal(t, 200, status, "%v", resp)
	}
	status, resp := e.adjust(admin, u, "debit-1", map[string]any{"amount": "2", "credit": false, "note": "correction"})
	require.Equal(t, 200, status, "%v", resp)

	rows, err := e.db.SQL.Query(`SELECT user_id, target_type, target_id, ip, detail FROM audit_logs WHERE action = 'balance.adjust' ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	var details []map[string]any
	for rows.Next() {
		var actor int64
		var targetType, target, ip string
		var raw []byte
		require.NoError(t, rows.Scan(&actor, &targetType, &target, &ip, &raw))
		require.Equal(t, admin, actor)
		require.Equal(t, "user", targetType)
		require.Equal(t, itoa(u), target)
		require.Equal(t, "192.0.2.1", ip) // httptest's client address
		var d map[string]any
		require.NoError(t, json.Unmarshal(raw, &d))
		details = append(details, d)
	}
	require.NoError(t, rows.Err())
	require.Len(t, details, 2)
	require.Equal(t, "12.5", details[0]["amount"])
	require.Equal(t, "credit", details[0]["direction"])
	require.Equal(t, "goodwill", details[0]["note"])
	require.Equal(t, "12.5", details[0]["balance_after"])
	require.Equal(t, "2", details[1]["amount"])
	require.Equal(t, "debit", details[1]["direction"])
	require.Equal(t, "correction", details[1]["note"])
	require.Equal(t, "10.5", details[1]["balance_after"])
}

// A debit never takes the balance below zero (security audit L-4, a
// regression from the old backend): decided under the balance row's lock,
// refused with 400 naming the balance; exactly down to zero is allowed, and
// a retry of a debit already applied is still its duplicate.
func TestAdjustBalanceNoOverdraft(t *testing.T) {
	e := newEnv(t)
	admin, u := e.user("admin@example.com"), e.user("user@example.com")
	e.mustCall(admin, 200, "POST", "/users/"+itoa(u)+"/balance/adjust", map[string]any{"amount": "10", "credit": true, "note": "seed"}, "Idempotency-Key", "seed")

	for _, amount := range []string{"10.00000001", "11", "1000000000000"} {
		status, resp := e.adjust(admin, u, "over-"+amount, map[string]any{"amount": amount, "credit": false, "note": "too much"})
		require.Equal(t, 400, status, amount)
		field, msg := fieldError(t, resp)
		require.Equal(t, "amount", field)
		require.Contains(t, msg, "10")
	}
	require.True(t, e.balanceOf(u).Equal(decimal.NewFromInt(10)))
	// A user without a balance row has nothing to take.
	other := e.user("other@example.com")
	status, _ := e.adjust(admin, other, "none", map[string]any{"amount": "0.00000001", "credit": false, "note": "x"})
	require.Equal(t, 400, status)
	require.Equal(t, 1, e.count(`SELECT count(*) FROM balance_ledger`))

	res := data(e.mustCall(admin, 200, "POST", "/users/"+itoa(u)+"/balance/adjust", map[string]any{"amount": "10", "credit": false, "note": "all"}, "Idempotency-Key", "all"))
	require.Equal(t, "0", res["balance_after"])
	require.True(t, e.balanceOf(u).IsZero())
	res = data(e.mustCall(admin, 200, "POST", "/users/"+itoa(u)+"/balance/adjust", map[string]any{"amount": "10", "credit": false, "note": "all"}, "Idempotency-Key", "all"))
	require.Equal(t, true, res["duplicate"])
	status, _ = e.adjust(admin, u, "after", map[string]any{"amount": "0.00000001", "credit": false, "note": "x"})
	require.Equal(t, 400, status)
	require.True(t, e.balanceOf(u).IsZero())
}

// A credit is at most core.MaxCreditPerTx (field error), and one that would
// take the balance past numeric(20,8) is a 400, not the database's 500.
func TestAdjustBalanceCreditLimits(t *testing.T) {
	e := newEnv(t)
	admin, u := e.user("admin@example.com"), e.user("user@example.com")
	status, resp := e.adjust(admin, u, "over", map[string]any{"amount": core.MaxCreditPerTx.Add(decimal.New(1, -8)).String(), "credit": true, "note": "big"})
	require.Equal(t, 400, status)
	field, _ := fieldError(t, resp)
	require.Equal(t, "amount", field)
	require.True(t, e.balanceOf(u).IsZero())

	res := data(e.mustCall(admin, 200, "POST", "/users/"+itoa(u)+"/balance/adjust",
		map[string]any{"amount": core.MaxCreditPerTx.String(), "credit": true, "note": "max"}, "Idempotency-Key", "max"))
	require.Equal(t, core.MaxCreditPerTx.String(), res["balance_after"])

	e.exec(`UPDATE user_balances SET balance = 999999999999 WHERE user_id = $1`, u)
	status, resp = e.adjust(admin, u, "overflow", map[string]any{"amount": "1", "credit": true, "note": "overflow"})
	require.Equal(t, 400, status, "%v", resp)
	field, _ = fieldError(t, resp)
	require.Equal(t, "amount", field)
	status, resp = e.adjust(admin, u, "fits", map[string]any{"amount": "0.99999999", "credit": true, "note": "fits"})
	require.Equal(t, 200, status, "%v", resp)
}

// min_balance is 0 or more with at most 8 decimal places (security audit
// L-5): a negative minimum would be credit for every user.
func TestBillingSettingsMinBalanceValidated(t *testing.T) {
	e := newEnv(t)
	admin := e.user("admin@example.com")
	for _, v := range []string{"-0.01", "-5", "0.123456789"} {
		status, resp := e.call(admin, "PUT", "/settings/billing", map[string]any{"min_balance": v})
		require.Equal(t, 400, status, v)
		field, _ := fieldError(t, resp)
		require.Equal(t, "min_balance", field, v)
	}
	s, err := e.svc.Settings(context.Background())
	require.NoError(t, err)
	require.True(t, s.MinBalance.IsZero())
	for _, v := range []string{"0", "0.12345678", "3"} {
		st := data(e.mustCall(admin, 200, "PUT", "/settings/billing", map[string]any{"min_balance": v}))
		require.Equal(t, v, st["min_balance"])
	}
}
