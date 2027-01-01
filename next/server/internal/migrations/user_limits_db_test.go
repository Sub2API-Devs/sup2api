package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const userLimitsMigration = "0139_user_limits.sql"

// 0139 clears the default of 5 nobody chose from every user, deleted ones
// too, and adds the caps; a second run keeps what was set since, a 5 as well.
func TestMigration0139UserLimits(t *testing.T) {
	m := newMigrationDB(t, userLimitsMigration)
	m.exec(`INSERT INTO users (email, password_hash) VALUES ('a@x', ''), ('b@x', '')`)
	m.exec(`INSERT INTO users (email, password_hash, max_concurrency, deleted_at) VALUES ('c@x', '', 9, now())`)
	caps := `SELECT email || ' ' || rpm_limit || ' ' || tpm_limit || ' ' || max_concurrency FROM users`
	require.Equal(t, "a@x 5, b@x 5, c@x 9", m.rows(`SELECT email || ' ' || max_concurrency FROM users`))

	m.migrateFirst()
	require.Equal(t, "a@x 0 0 0, b@x 0 0 0, c@x 0 0 0", m.rows(caps))
	m.exec(`INSERT INTO users (email, password_hash) VALUES ('d@x', '')`)
	m.exec(`UPDATE users SET max_concurrency = 5, rpm_limit = 60, tpm_limit = 1000000000000 WHERE email = 'a@x'`)

	m.rerun()
	require.Equal(t, "a@x 60 1000000000000 5, b@x 0 0 0, c@x 0 0 0, d@x 0 0 0", m.rows(caps))
	for _, column := range []string{"rpm_limit", "tpm_limit", "max_concurrency"} {
		require.ErrorContains(t, m.try(`UPDATE users SET `+column+` = -1`), "users_limits_chk")
	}
}
