package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const redeemValueMigration = "0133_redeem_code_value_check.sql"

// 0133 adds CHECK (value > 0) to redeem_codes NOT VALID: a historic row
// worth nothing (0126 copied the payment plugin's codes unchecked) does not
// fail the upgrade and is kept, every row written afterwards must be worth
// something, and a second run changes nothing.
func TestMigration0133RedeemCodeValuePositive(t *testing.T) {
	m := newMigrationDB(t, redeemValueMigration)
	m.exec(`INSERT INTO redeem_codes (code_hash, code_tail, value) VALUES ('h-zero', '0000', 0), ('h-neg', '0001', -5), ('h-ok', '0002', 1)`)
	m.migrateFirst()

	require.Equal(t, "-5.00000000 0.00000000 1.00000000", m.read(`SELECT string_agg(value::text, ' ' ORDER BY value) FROM redeem_codes`))
	require.Equal(t, "false", m.read(`SELECT convalidated::text FROM pg_constraint WHERE conname = 'redeem_codes_value_positive'`))
	for _, v := range []string{"0", "-0.00000001"} {
		require.ErrorContains(t, m.try(`INSERT INTO redeem_codes (code_hash, code_tail, value) VALUES ('h-new', '0003', `+v+`)`), "redeem_codes_value_positive")
	}
	require.ErrorContains(t, m.try(`UPDATE redeem_codes SET value = 0 WHERE code_hash = 'h-ok'`), "redeem_codes_value_positive")
	m.exec(`INSERT INTO redeem_codes (code_hash, code_tail, value) VALUES ('h-new', '0003', 0.00000001)`)

	m.rerun()
	require.Equal(t, "1", m.read(`SELECT count(*) FROM pg_constraint WHERE conname = 'redeem_codes_value_positive'`))
}
