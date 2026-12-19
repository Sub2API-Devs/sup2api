package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const dropPrechargesMigration = "0137_drop_request_precharges.sql"

// 0137 refunds the reservations older cores left, as their release did
// (the ledger row, the balance), also those of a request whose usage row is
// still pending or failed (whose attempts start again), skips one whose
// refund was written already, and drops the table; a second run changes
// nothing.
func TestMigration0137RefundsAndDropsPrecharges(t *testing.T) {
	m := newMigrationDB(t, dropPrechargesMigration)
	m.exec(`INSERT INTO users (email, password_hash) VALUES ('a@x', ''), ('b@x', '')`)
	a := m.read(`SELECT id FROM users WHERE email = 'a@x'`)
	b := m.read(`SELECT id FROM users WHERE email = 'b@x'`)
	m.exec(`INSERT INTO user_balances (user_id, balance) VALUES (` + a + `, 10), (` + b + `, 1)`)
	// a: two expired reservations and one whose request's usage row failed
	// after using up its attempts; b: one whose refund exists already.
	m.exec(`INSERT INTO request_precharges (request_id, user_id, amount, created_at, expires_at) VALUES
		('r1', ` + a + `, 0.082, now() - interval '2 days', now() - interval '1 day'),
		('r2', ` + a + `, 0.082, now() - interval '2 days', now() - interval '1 day'),
		('r3', ` + a + `, 0.5, now(), now() + interval '1 day'),
		('r4', ` + b + `, 2, now(), now() + interval '1 day')`)
	m.exec(`INSERT INTO usage_logs (request_id, user_id, api_key_id, group_id, protocol, endpoint, status_code, success, billing_status, total_cost, billing_detail)
		VALUES ('r3', ` + a + `, 1, 1, 'p', '/e', 200, true, 'failed', 0, '{"attempts": 10, "error": "timeout"}'),
		       ('r1', ` + a + `, 1, 1, 'p', '/e', 200, true, 'billed', 0.05, '{"attempts": 3}')`)
	m.exec(`INSERT INTO balance_ledger (user_id, delta, balance_after, kind, ref_type, ref_id, idempotency_key)
		VALUES (` + b + `, 2, 3, 'refund', 'precharge', 'r4', 'precharge_release:r4')`)
	m.migrateFirst()

	require.Equal(t, "10.66400000", m.read(`SELECT balance::text FROM user_balances WHERE user_id = `+a))
	require.Equal(t, "1.00000000", m.read(`SELECT balance::text FROM user_balances WHERE user_id = `+b))
	require.Equal(t, "r1 0.08200000 10.08200000, r2 0.08200000 10.16400000, r3 0.50000000 10.66400000",
		m.rows(`SELECT ref_id || ' ' || delta || ' ' || balance_after FROM balance_ledger
			WHERE user_id = `+a+` AND kind = 'refund' AND ref_type = 'precharge'`))
	require.Equal(t, "1", m.read(`SELECT count(*) FROM balance_ledger WHERE idempotency_key = 'precharge_release:r4'`))
	// The failed row is retried again; the billed one is left alone.
	require.Equal(t, "r1 3, r3 0", m.rows(`SELECT request_id || ' ' || (billing_detail->>'attempts') FROM usage_logs`))
	require.Equal(t, "", m.read(`SELECT coalesce(to_regclass('request_precharges')::text, '')`))

	m.rerun()
	require.Equal(t, "10.66400000", m.read(`SELECT balance::text FROM user_balances WHERE user_id = `+a))
}
