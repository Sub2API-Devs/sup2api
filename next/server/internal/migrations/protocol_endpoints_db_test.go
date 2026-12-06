package migrations_test

import (
	"cmp"
	"database/sql"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	endpointsMigration = "0132_merge_protocol_endpoints.sql"
	endpointsPrecheck  = "../../../deploy/rollback/protocol-endpoints-precheck.sql"
)

// seedEndpointAccounts makes accounts naming the merged ids in every column
// 0132 renames, one naming none, and one opening only image edits through
// extra_protocols with a listed (empty) protocols.
func seedEndpointAccounts(m *migrationDB) {
	m.exec(`INSERT INTO accounts (name, plugin_key, type, credentials_enc, protocols, extra_protocols, model_protocols, last_test_protocol) VALUES
		('both', 'acme', 'key', '', '{openai.images_edit,openai.chat,openai.images}', '{gemini.stream_generate,gemini.generate}',
		 '[{"models":["m1"],"protocols":["gemini.stream_generate","anthropic.messages"]},{"models":["*"],"protocols":["openai.images","openai.images_edit"]},{"models":["m2"]}]',
		 'gemini.stream_generate'),
		('open', 'acme', 'key', '', NULL, '{openai.images_edit}', '[]', NULL),
		('plain', 'acme', 'key', '', '{openai.chat}', '{}', '[{"models":["m"],"protocols":["openai.chat"]}]', 'openai.chat'),
		('edit', 'acme', 'key', '', '{}', '{openai.images_edit,openai.chat}', '[]', NULL)`)
}

// seedEndpointConfig names the merged ids in the failure policy (its retry
// rules null), its history, a sticky rule and the converter choices, made
// and waiting; the plugin acme declares the images endpoint of its type.
func seedEndpointConfig(m *migrationDB) {
	m.exec(`INSERT INTO settings (key, value) VALUES
		('failure_policy', '{"revision":3,"retry_rules":null,"account_rules":[{"id":"r","match":{"models":[],"protocols":["gemini.stream_generate","gemini.generate"]}},{"id":"b","match":{"protocols":["openai.images"]}}]}'),
		('failure_policy_history', '{"policies":[{"retry_rules":[{"id":"h","match":{"protocols":["openai.images_edit"]}}]}]}')
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;
		INSERT INTO sticky_rules (name, source, key_sources, match) VALUES
		('s', 'admin', '[{"type":"header","name":"x"}]', '{"models":["m"],"protocols":["openai.images_edit","openai.chat"]}');
		INSERT INTO protocol_converter_choices (protocol, side, provider_plugin_key, owner, chosen_by) VALUES
		('openai.images_edit', 'inbound', 'old', 'core', 1), ('openai.images', 'inbound', 'kept', 'core', 1),
		('gemini.stream_generate', 'inbound', 'moved', 'core', 1);
		INSERT INTO plugins (key, name, status, active_version) VALUES ('acme', '{}', 'enabled', '1.0.0');
		INSERT INTO plugin_versions (plugin_key, version, manifest, manifest_hash, package_sha256, package_size, signature_status, converter_choices) VALUES
		('acme', '1.0.0', '{"accountTypes":[{"id":"key","platforms":[{"platform":"openai","endpoints":["images_generations"]}]}]}', 'h', 's', 1, 'unsigned',
		 '{"openai.images_edit/inbound":"replace","openai.images/inbound":"keep","gemini.stream_generate/inbound":"replace"}')`)
}

// seedEndpointUsage writes usage logs naming an old id, a form conversion
// among them and one naming it only as a middle hop; rollup rows of an old hour under both ids of one key (with
// and without an account), under an old id alone, and under a new id
// alone; and an async task and receipt of an old id.
func seedEndpointUsage(m *migrationDB) {
	m.exec(`INSERT INTO usage_logs (request_id, user_id, api_key_id, group_id, protocol, upstream_protocol, endpoint, status_code, success, conversion, created_at) VALUES
		('u1', 1, 1, 1, 'gemini.stream_generate', 'anthropic.messages', '/e', 200, true, '{"grade":"good","hops":["gemini.stream_generate","anthropic.messages"]}', '2026-01-01 10:10Z'),
		('u2', 1, 1, 1, 'anthropic.messages', 'openai.images_edit', '/e', 200, true, NULL, '2026-01-01 10:20Z'),
		('u3', 1, 1, 1, 'openai.chat', 'openai.chat', '/e', 200, true, NULL, '2026-01-01 10:30Z'),
		('u4', 1, 1, 1, 'gemini.stream_generate', 'gemini.generate', '/e', 200, true, '{"grade":"good","kind":"form","hops":["gemini.stream_generate","gemini.generate"]}', '2026-01-01 10:40Z'),
		('u5', 1, 1, 1, 'anthropic.messages', 'openai.chat', '/e', 200, true, '{"grade":"fair","hops":["anthropic.messages","gemini.stream_generate","openai.chat"]}', '2026-01-01 10:50Z');
		INSERT INTO usage_hourly SELECT '2026-01-01 10:00Z', 1, 1, 1, a, mo, mo, p, 'gemini', r, r, r, r, r, r, r, r, r, r, r, r, r, r, r, r, r
		  FROM (VALUES ('gemini.stream_generate', NULL, 'm', 2), ('gemini.generate', NULL, 'm', 3), ('gemini.generate', NULL, 'other', 11),
		               ('openai.images_edit', NULL, 'm', 5), ('openai.images_edit', 1, 'm', 13), ('openai.images', 1, 'm', 17), ('openai.chat', NULL, 'm', 7)) v(p, a, mo, r);
		INSERT INTO task_submission_receipts (request_id, public_id, plugin_key, kind, user_id, api_key_id, group_id, account_id, model, protocol)
		VALUES ('t1', 'p1', 'acme', 'video', 1, 1, 1, 1, 'm', 'openai.images_edit');
		INSERT INTO async_tasks (public_id, plugin_key, kind, upstream_ref_id, user_id, api_key_id, group_id, account_id, model, protocol,
		    usage_log_id, snapshot_id_paths, next_check_at, deadline_at)
		SELECT 'p1', 'acme', 'video', 'r1', 1, 1, 1, 1, 'm', 'gemini.stream_generate', id, '[]', now(), now() FROM usage_logs WHERE request_id = 'u1'`)
}

// seedEndpointPairs makes accounts of a type of the plugin pair declaring
// one endpoint of both merged protocols (image edits, the Gemini stream):
// tail opens the other two in extra_protocols around another protocol,
// images first (not in name order); held already lists the merged image
// protocol in its protocols.
func seedEndpointPairs(m *migrationDB) {
	m.exec(`INSERT INTO plugins (key, name, status, active_version) VALUES ('pair', '{}', 'enabled', '1.0.0');
		INSERT INTO plugin_versions (plugin_key, version, manifest, manifest_hash, package_sha256, package_size, signature_status) VALUES
		('pair', '1.0.0', '{"accountTypes":[{"id":"duo","platforms":[{"platform":"openai","endpoints":["images_edits"]},{"platform":"gemini","endpoints":["stream_generate_content"]}]}]}', 'h', 's', 1, 'unsigned');
		INSERT INTO accounts (name, plugin_key, type, credentials_enc, protocols, extra_protocols) VALUES
		('tail', 'pair', 'duo', '', '{openai.chat}', '{openai.images,anthropic.messages,gemini.generate}'),
		('held', 'pair', 'duo', '', '{openai.images_edit,openai.chat}', '{openai.images}')`)
}

func seedEndpoints(m *migrationDB) {
	m.t.Helper()
	seedEndpointAccounts(m)
	seedEndpointConfig(m)
	seedEndpointUsage(m)
}

// endpointsState is every value 0132 may write, as text.
func endpointsState(m *migrationDB) string {
	return m.read(`SELECT jsonb_build_object(
		'accounts', (SELECT jsonb_agg(jsonb_build_array(name, protocols, extra_protocols, model_protocols, last_test_protocol) ORDER BY id) FROM accounts),
		'settings', (SELECT jsonb_object_agg(key, value) FROM settings WHERE key LIKE 'failure_policy%'),
		'sticky', (SELECT jsonb_agg(match ORDER BY id) FROM sticky_rules WHERE source = 'admin'),
		'choices', (SELECT jsonb_agg(jsonb_build_array(protocol, side, provider_plugin_key) ORDER BY protocol, side) FROM protocol_converter_choices),
		'pending', (SELECT jsonb_agg(converter_choices) FROM plugin_versions),
		'logs', (SELECT jsonb_agg(jsonb_build_array(request_id, protocol, upstream_protocol, conversion) ORDER BY id) FROM usage_logs),
		'hourly', (SELECT jsonb_agg(to_jsonb(h) ORDER BY protocol, requests) FROM usage_hourly h),
		'tasks', (SELECT jsonb_agg(protocol) FROM async_tasks),
		'receipts', (SELECT jsonb_agg(protocol) FROM task_submission_receipts))::text`)
}

// 0132 renames the merged ids in an account's lists and keeps each
// protocol once, where it first stood; NULL protocols stay NULL.
func TestMigration0132MergesAccountProtocols(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpointAccounts(m)
	m.migrateFirst()

	both := m.account("both")
	require.Equal(t, []string{"openai.images", "openai.chat"}, both.Protocols)
	require.Equal(t, []string{"gemini.generate"}, both.Extra)
	require.Equal(t, `[{"models": ["m1"], "protocols": ["gemini.generate", "anthropic.messages"]}, {"models": ["*"], "protocols": ["openai.images"]}, {"models": ["m2"]}]`,
		m.read(`SELECT model_protocols::text FROM accounts WHERE name = 'both'`))
	require.Equal(t, "gemini.generate", m.read(`SELECT last_test_protocol FROM accounts WHERE name = 'both'`))

	open := m.account("open")
	require.Nil(t, open.Protocols)
	require.Equal(t, []string{"openai.images"}, open.Extra)
	require.Equal(t, "", m.read(`SELECT coalesce(last_test_protocol, '') FROM accounts WHERE name = 'open'`))
	require.Equal(t, []string{"openai.chat"}, m.account("plain").Protocols)
}

// A type declaring one endpoint of a pair (acme's declares images
// generations) loses the merged protocol from extra_protocols: its own now,
// added to the end of a listed protocols (opening one endpoint opens both);
// NULL protocols (all of them) stay NULL.
func TestMigration0132DropsDeclaredExtraProtocols(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpointAccounts(m)
	seedEndpointConfig(m)
	m.migrateFirst()

	require.Empty(t, m.account("open").Extra)
	require.Nil(t, m.account("open").Protocols)
	require.Equal(t, []string{"openai.images"}, m.account("edit").Protocols)
	require.Equal(t, []string{"openai.chat"}, m.account("edit").Extra)
	require.Equal(t, []string{"gemini.generate"}, m.account("both").Extra)
	require.Equal(t, []string{"openai.images", "openai.chat"}, m.account("both").Protocols)
}

// A type declaring one endpoint of both pairs hands both merged protocols
// to the end of protocols, in their extra_protocols order, other extra
// protocols staying; a protocol protocols already lists is not repeated.
func TestMigration0132DropsTwoDeclaredExtraProtocols(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpointPairs(m)
	m.migrateFirst()

	tail, held := m.account("tail"), m.account("held")
	require.Equal(t, []string{"openai.chat", "openai.images", "gemini.generate"}, tail.Protocols)
	require.Equal(t, []string{"anthropic.messages"}, tail.Extra)
	require.Equal(t, []string{"openai.images", "openai.chat"}, held.Protocols)
	require.Empty(t, held.Extra)
}

// The failure policy, its history and sticky rules are renamed in place;
// a converter choice of an old id gives way to the new id's own choice,
// made or waiting on a version, and is renamed where there is none.
func TestMigration0132MergesConfiguration(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpointConfig(m)
	m.migrateFirst()

	require.Equal(t, `["gemini.generate"]`, m.read(`SELECT value #>> '{account_rules,0,match,protocols}' FROM settings WHERE key = 'failure_policy'`))
	require.Equal(t, "3 null", m.read(`SELECT concat_ws(' ', value ->> 'revision', value -> 'retry_rules') FROM settings WHERE key = 'failure_policy'`))
	require.Equal(t, `["openai.images"]`, m.read(`SELECT value #>> '{policies,0,retry_rules,0,match,protocols}' FROM settings WHERE key = 'failure_policy_history'`))
	require.Equal(t, `{"models": ["m"], "protocols": ["openai.images", "openai.chat"]}`, m.read(`SELECT match::text FROM sticky_rules WHERE name = 's'`))
	require.Equal(t, "gemini.generate inbound moved, openai.images inbound kept",
		m.rows(`SELECT protocol || ' ' || side || ' ' || provider_plugin_key FROM protocol_converter_choices`))
	require.Equal(t, `{"openai.images/inbound": "keep", "gemini.generate/inbound": "replace"}`,
		m.read(`SELECT converter_choices::text FROM plugin_versions WHERE plugin_key = 'acme'`))
}

// Usage records are rewritten, an old id only in the hops included: a list
// keeps a protocol once, but the hops of a conversion are a path and keep
// both of a form conversion.
func TestMigration0132RenamesUsageLogs(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpointUsage(m)
	m.migrateFirst()

	require.Equal(t, `u1 gemini.generate anthropic.messages ["gemini.generate", "anthropic.messages"], `+
		`u2 anthropic.messages openai.images -, u3 openai.chat openai.chat -, `+
		`u4 gemini.generate gemini.generate ["gemini.generate", "gemini.generate"], `+
		`u5 anthropic.messages openai.chat ["anthropic.messages", "gemini.generate", "openai.chat"]`,
		m.rows(`SELECT request_id || ' ' || protocol || ' ' || upstream_protocol || ' ' || coalesce((conversion -> 'hops')::text, '-') FROM usage_logs`))
	require.Equal(t, "gemini.generate", m.read(`SELECT protocol FROM async_tasks`))
	require.Equal(t, "openai.images", m.read(`SELECT protocol FROM task_submission_receipts`))
}

// Rollup rows meeting on one key once renamed are summed into one, a NULL
// account apart from an account; a row of a new id on a key no old row
// meets is not touched, and no hour is marked for a recount.
func TestMigration0132MergesUsageHourly(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpointUsage(m)
	marks := m.read(`SELECT count(*)::text FROM usage_hourly_dirty`)
	other := `SELECT xmin::text FROM usage_hourly WHERE model = 'other'`
	untouched := m.read(other)
	m.migrateFirst()

	require.Equal(t, "gemini.generate - m 5 5.00, gemini.generate - other 11 11.00, openai.chat - m 7 7.00, openai.images - m 5 5.00, openai.images 1 m 30 30.00",
		m.rows(`SELECT concat_ws(' ', protocol, coalesce(account_id::text, '-'), model, requests, to_char(total_cost, 'FM990.00')) FROM usage_hourly`))
	require.Equal(t, "5 5 5 5 5 5 5 5 5 5 5 5 5 5 5", m.read(`SELECT concat_ws(' ', success, input_tokens, output_tokens, cache_read_tokens,
		cache_write_tokens, standard_cost, prompt_rows, prompt_tokens, anomalous_rows, estimated_rows, estimated_cost,
		latency_sum, latency_rows, first_token_sum, first_token_rows) FROM usage_hourly WHERE protocol = 'gemini.generate' AND model = 'm'`))
	require.Equal(t, untouched, m.read(other))
	require.Equal(t, marks, m.read(`SELECT count(*)::text FROM usage_hourly_dirty`))
	require.Equal(t, "true", m.read(`SELECT (tgenabled = 'O')::text FROM pg_trigger WHERE tgname = 'usage_hourly_mark_update'`))
}

// A second run changes nothing, and no old id is left anywhere.
func TestMigration0132Idempotent(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpoints(m)
	seedEndpointPairs(m)
	m.migrateFirst()
	state := endpointsState(m)
	require.NotRegexp(t, `openai\.images_edit|gemini\.stream_generate`, state)
	m.rerun()
	require.Equal(t, state, endpointsState(m))
}

// readEndpointsPrecheck runs the precheck script in a read-only
// transaction: the old_ids counts by subject, and every other line as
// "section subject account field models has gains rows" with "-" for NULL.
func readEndpointsPrecheck(m *migrationDB) (counts map[string]int64, lines []string) {
	m.t.Helper()
	script, err := os.ReadFile(endpointsPrecheck)
	require.NoError(m.t, err)
	tx, err := m.db.SQL.BeginTx(m.ctx, &sql.TxOptions{ReadOnly: true})
	require.NoError(m.t, err)
	defer func() { require.NoError(m.t, tx.Rollback()) }()
	rows, err := tx.QueryContext(m.ctx, string(script))
	require.NoError(m.t, err)
	defer rows.Close()
	counts = map[string]int64{}
	for rows.Next() {
		var section, subject, name, state, field, models, has, gains string
		var id, n int64
		require.NoError(m.t, rows.Scan(&section, text(&subject), number(&id), text(&name), text(&state),
			text(&field), text(&models), text(&has), text(&gains), number(&n)))
		if section == "old_ids" {
			counts[subject] = n
			continue
		}
		cols := []string{section, subject, name, field, models, has, gains, strconv.FormatInt(n, 10)}
		for i, c := range cols {
			cols[i] = cmp.Or(c, "-")
		}
		lines = append(lines, strings.Join(cols, " "))
	}
	require.NoError(m.t, rows.Err())
	return counts, lines
}

// The precheck counts what 0132 renames and lists what the merge opens:
// an account or rule list holding one id of a pair, the converter choices
// it drops or moves, and the types declaring one endpoint of a merged
// protocol.
func TestProtocolEndpointsPrecheck(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpoints(m)
	counts, lines := readEndpointsPrecheck(m)
	require.Equal(t, map[string]int64{"accounts.protocols": 1, "accounts.extra_protocols": 3, "accounts.model_protocols": 1,
		"accounts.last_test_protocol": 1, "settings.failure_policy": 1, "settings.failure_policy_history": 1, "sticky_rules.match": 1,
		"protocol_converter_choices.protocol": 2, "plugin_versions.converter_choices": 1, "async_tasks.protocol": 1,
		"task_submission_receipts.protocol": 1, "usage_hourly.protocol": 3, "usage_logs.protocol|upstream_protocol|conversion": 4}, counts)
	require.Equal(t, []string{
		"converter_choice gemini.stream_generate/inbound - renamed - moved - 0",
		"converter_choice openai.images_edit/inbound - dropped - old kept 0",
		"one_endpoint_type acme/key - openai - images_generations images_edits 4",
		"one_of_pair failure_policy - account_rules/b - openai.images openai.images_edit 0",
		"one_of_pair sticky_rules - s - openai.images_edit openai.images 0",
		"one_of_pair - both model_protocols[0] m1 gemini.stream_generate gemini.generate 0",
		"one_of_pair - open extra_protocols - openai.images_edit openai.images 0",
		"one_of_pair - edit extra_protocols - openai.images_edit openai.images 0",
	}, lines)

	m.migrateFirst()
	counts, _ = readEndpointsPrecheck(m)
	for subject, n := range counts {
		require.Zero(t, n, subject)
	}
}
