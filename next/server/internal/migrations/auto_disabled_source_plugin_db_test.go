package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const autoDisabledSourcePluginMigration = "0140_account_auto_disabled_source_plugin.sql"

// 0140 adds deferred_auto_disable_source, backfills existing modelcheck
// disables (and any held back under an active usage_limit disable) without
// tripping the 0070 or 0053/0138 triggers or touching any other rows, keeps
// later rows untouched on re-run, and extends the trigger to clear
// deferred_auto_disable_source once the account is no longer usage_limit's.
func TestMigration0140AutoDisabledSourcePlugin(t *testing.T) {
	m := newMigrationDB(t, autoDisabledSourcePluginMigration)
	m.exec(`
		SET sup2api.auto_disabled_source = 'written';
		INSERT INTO accounts (name, plugin_key, type, credentials_enc, status, status_reason, auto_disabled_source,
			deferred_auto_disable, deferred_auto_disable_reason)
		VALUES
			('mc_active_disable', 'codex', 'oauth', '', 'auto_disabled', 'modelcheck: fingerprint mismatch on gpt-5', '', false, ''),
			('mc_deferred',       'codex', 'oauth', '', 'auto_disabled', 'usage limit reached: $6.00 / $5.00 (total)', 'usage_limit', true, 'modelcheck: fingerprint mismatch on gpt-5'),
			('other_deferred',    'codex', 'oauth', '', 'auto_disabled', 'usage limit reached: $6.00 / $5.00 (total)', 'usage_limit', true, 'cooldown'),
			('limit_lookalike',   'codex', 'oauth', '', 'auto_disabled', 'modelcheck: lookalike under usage_limit', 'usage_limit', false, ''),
			('policy_disable',    'codex', 'oauth', '', 'auto_disabled', 'quota exhausted', '', false, ''),
			('no_space_prefix',   'codex', 'oauth', '', 'auto_disabled', 'modelcheck:without-space', '', false, ''),
			('manual_disable',    'codex', 'oauth', '', 'disabled',      'modelcheck: manual note', '', false, ''),
			('active_acct',       'codex', 'oauth', '', 'active',        'modelcheck: stale note', '', false, '');
		INSERT INTO account_quota_snapshots (account_id, windows, updated_at, auto_refresh)
		SELECT id, '{"5h":{"used_percent":40}}', now(), true FROM accounts;
		RESET sup2api.auto_disabled_source;
	`)

	snapBefore := m.rows(`SELECT a.name || ':' || q.generation || ':' || q.windows::text FROM accounts a JOIN account_quota_snapshots q ON q.account_id = a.id ORDER BY a.id`)

	m.migrateFirst()

	stateQuery := `SELECT name || '=' || status || '|' || auto_disabled_source || '|' || deferred_auto_disable || '|' || deferred_auto_disable_source FROM accounts`
	require.Equal(t,
		"active_acct=active||false|, "+
			"limit_lookalike=auto_disabled|usage_limit|false|, "+
			"manual_disable=disabled||false|, "+
			"mc_active_disable=auto_disabled|modelcheck|false|, "+
			"mc_deferred=auto_disabled|usage_limit|true|modelcheck, "+
			"no_space_prefix=auto_disabled||false|, "+
			"other_deferred=auto_disabled|usage_limit|true|, "+
			"policy_disable=auto_disabled||false|",
		m.rows(stateQuery))

	// Quota snapshots and their generations were untouched by the backfill.
	snapAfter := m.rows(`SELECT a.name || ':' || q.generation || ':' || q.windows::text FROM accounts a JOIN account_quota_snapshots q ON q.account_id = a.id ORDER BY a.id`)
	require.Equal(t, snapBefore, snapAfter)

	// Re-running 0140 is a no-op: a row written since with source='' and a
	// 'modelcheck: ' reason (e.g. from an older node during rolling upgrade)
	// stays untouched.
	m.exec(`INSERT INTO accounts (name, plugin_key, type, credentials_enc, status, status_reason)
		VALUES ('post_migration', 'codex', 'oauth', '', 'auto_disabled', 'modelcheck: written without source')`)
	m.rerun()
	require.Equal(t, "post_migration=auto_disabled||false|",
		m.rows(`SELECT name || '=' || status || '|' || auto_disabled_source || '|' || deferred_auto_disable || '|' || deferred_auto_disable_source FROM accounts WHERE name = 'post_migration'`))

	// Trigger clears deferred_auto_disable_source once the account leaves usage_limit.
	m.exec(`UPDATE accounts SET status = 'active', status_reason = '' WHERE name = 'mc_deferred'`)
	require.Equal(t, "mc_deferred=active||false|",
		m.rows(`SELECT name || '=' || status || '|' || auto_disabled_source || '|' || deferred_auto_disable || '|' || deferred_auto_disable_source FROM accounts WHERE name = 'mc_deferred'`))
}
