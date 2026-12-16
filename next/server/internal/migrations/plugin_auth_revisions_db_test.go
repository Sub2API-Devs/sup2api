package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const authRevisionsMigration = "0136_plugin_auth_revisions.sql"

// 0136 gives every plugin an authorization revision (1 for the plugins it
// finds) and triggers that raise it in the transaction of every write a
// grant snapshot is read from: grant and staged grant rows (both plugins
// when a row moves), a TRUNCATE of either table (every plugin), and the
// plugins columns config_enc, egress_policy and resource_limits. Other
// plugins columns leave it alone; a new plugin starts at 1; a second run
// changes nothing.
func TestMigration0136PluginAuthRevisions(t *testing.T) {
	m := newMigrationDB(t, authRevisionsMigration)
	m.exec(`INSERT INTO plugins (key, name, status) VALUES ('pa', '{}', 'enabled'), ('pb', '{}', 'installed')`)
	m.migrateFirst()
	revs := func() string {
		return m.rows(`SELECT plugin_key || '=' || revision FROM plugin_auth_revisions`)
	}
	require.Equal(t, "pa=1, pb=1", revs())

	step := func(want, sql string) {
		t.Helper()
		m.exec(sql)
		require.Equal(t, want, revs(), sql)
	}
	// plugin_permission_grants
	step("pa=2, pb=1", `INSERT INTO plugin_permission_grants (plugin_key, permission, status, plugin_version, manifest_hash)
		VALUES ('pa', 'kv', 'granted', '1.0.0', 'h')`)
	step("pa=3, pb=1", `UPDATE plugin_permission_grants SET status = 'revoked' WHERE plugin_key = 'pa'`)
	step("pa=4, pb=2", `UPDATE plugin_permission_grants SET plugin_key = 'pb' WHERE plugin_key = 'pa'`)
	step("pa=4, pb=3", `DELETE FROM plugin_permission_grants WHERE plugin_key = 'pb'`)
	step("pa=4, pb=3", `UPDATE plugin_permission_grants SET status = 'granted' WHERE plugin_key = 'pa'`) // no row
	// plugin_staged_grants
	m.exec(`INSERT INTO plugin_versions (plugin_key, version, manifest, manifest_hash, package_sha256, package_size, signature_status)
		VALUES ('pa', '2.0.0', '{}', 'h', 's', 1, 'unsigned'), ('pb', '2.0.0', '{}', 'h', 's', 1, 'unsigned')`)
	require.Equal(t, "pa=4, pb=3", revs(), "plugin_versions is not read by a snapshot")
	step("pa=5, pb=3", `INSERT INTO plugin_staged_grants (plugin_key, version, permission, status, manifest_hash)
		VALUES ('pa', '2.0.0', 'kv', 'granted', 'h')`)
	step("pa=6, pb=3", `UPDATE plugin_staged_grants SET status = 'denied'`)
	step("pa=7, pb=4", `UPDATE plugin_staged_grants SET plugin_key = 'pb'`)
	step("pa=7, pb=5", `DELETE FROM plugin_staged_grants`)
	// TRUNCATE: every plugin, rows or not.
	step("pa=8, pb=6", `TRUNCATE plugin_permission_grants`)
	step("pa=9, pb=7", `TRUNCATE plugin_staged_grants`)
	// plugins: the snapshot's columns only.
	step("pa=10, pb=7", `UPDATE plugins SET config_enc = '\x01' WHERE key = 'pa'`)
	step("pa=10, pb=7", `UPDATE plugins SET config_enc = '\x01' WHERE key = 'pa'`) // unchanged value
	step("pa=11, pb=7", `UPDATE plugins SET config_enc = NULL WHERE key = 'pa'`)
	step("pa=12, pb=7", `UPDATE plugins SET egress_policy = 'allowlist' WHERE key = 'pa'`)
	step("pa=12, pb=8", `UPDATE plugins SET resource_limits = '{"memory_mb": 64}' WHERE key = 'pb'`)
	step("pa=12, pb=8", `UPDATE plugins SET status = 'disabled', status_reason = 'x', row_version = row_version + 1,
		updated_at = now(), active_version = '1.0.0', desired_version = '2.0.0'`)
	step("pa=12, pb=8, pc=1", `INSERT INTO plugins (key, name, status) VALUES ('pc', '{}', 'installed')`)

	m.rerun()
	require.Equal(t, "pa=12, pb=8, pc=1", revs())
	require.Equal(t, "6", m.read(`SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'plugin_auth_revision%'`))
}

// The grants a foreign key deletes raise the revision too: deleting a
// plugins row (uninstall) cascades to its grants, deleting a plugin_versions
// row to its staged grants. A key installed again keeps counting upwards
// from where it was, so no snapshot of the old install matches.
func TestMigration0136CascadesAndReinstall(t *testing.T) {
	m := newMigrationDB(t, authRevisionsMigration)
	m.migrateFirst()
	rev := func() string { return m.read(`SELECT revision FROM plugin_auth_revisions WHERE plugin_key = 'pa'`) }
	step := func(want, sql string) {
		t.Helper()
		m.exec(sql)
		require.Equal(t, want, rev(), sql)
	}
	install := `INSERT INTO plugins (key, name, status) VALUES ('pa', '{}', 'enabled');
		INSERT INTO plugin_versions (plugin_key, version, manifest, manifest_hash, package_sha256, package_size, signature_status)
		VALUES ('pa', '2.0.0', '{}', 'h', 's', 1, 'unsigned');
		INSERT INTO plugin_permission_grants (plugin_key, permission, status, plugin_version, manifest_hash)
		VALUES ('pa', 'kv', 'granted', '1.0.0', 'h');
		INSERT INTO plugin_staged_grants (plugin_key, version, permission, status, manifest_hash)
		VALUES ('pa', '2.0.0', 'kv', 'granted', 'h')`
	step("3", install)
	step("4", `DELETE FROM plugin_versions WHERE plugin_key = 'pa'`) // cascades to the staged grant
	require.Equal(t, "0", m.read(`SELECT count(*) FROM plugin_staged_grants`))
	step("5", `DELETE FROM plugins WHERE key = 'pa'`) // uninstall: cascades to the grant
	require.Equal(t, "0", m.read(`SELECT count(*) FROM plugin_permission_grants`))
	step("8", install)
	step("10", `DELETE FROM plugins WHERE key = 'pa'`) // both cascades at once
}
