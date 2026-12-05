package migrations_test

import (
	"cmp"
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
// 0132 renames, and one naming none.
func seedEndpointAccounts(m *migrationDB) {
	m.exec(`INSERT INTO accounts (name, plugin_key, type, credentials_enc, protocols, extra_protocols, model_protocols, last_test_protocol) VALUES
		('both', 'acme', 'key', '', '{openai.images_edit,openai.chat,openai.images}', '{gemini.stream_generate,gemini.generate}',
		 '[{"models":["m1"],"protocols":["gemini.stream_generate","anthropic.messages"]},{"models":["*"],"protocols":["openai.images","openai.images_edit"]},{"models":["m2"]}]',
		 'gemini.stream_generate'),
		('open', 'acme', 'key', '', NULL, '{openai.images_edit}', '[]', NULL),
		('plain', 'acme', 'key', '', '{openai.chat}', '{}', '[{"models":["m"],"protocols":["openai.chat"]}]', 'openai.chat')`)
}

// seedEndpointConfig names the merged ids in the failure policy, its
// history, a sticky rule and the converter choices, made and waiting.
func seedEndpointConfig(m *migrationDB) {
	m.exec(`INSERT INTO settings (key, value) VALUES
		('failure_policy', '{"revision":3,"retry_rules":[{"id":"r","match":{"models":[],"protocols":["gemini.stream_generate","gemini.generate"]}}],"account_rules":[{"id":"a","match":{"protocols":[]}}]}'),
		('failure_policy_history', '{"policies":[{"account_rules":[{"id":"h","match":{"protocols":["openai.images_edit"]}}]}]}')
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

// seedEndpointUsage writes usage of an old hour under both ids of one key,
// under an old id alone, and an async task and receipt of an old id.
func seedEndpointUsage(m *migrationDB) {
	m.exec(`INSERT INTO usage_logs (request_id, user_id, api_key_id, group_id, protocol, upstream_protocol, endpoint, status_code, success, conversion, created_at) VALUES
		('u1', 1, 1, 1, 'gemini.stream_generate', 'anthropic.messages', '/e', 200, true, '{"grade":"good","hops":["gemini.stream_generate","anthropic.messages"]}', '2026-01-01 10:10Z'),
		('u2', 1, 1, 1, 'anthropic.messages', 'openai.images_edit', '/e', 200, true, NULL, '2026-01-01 10:20Z'),
		('u3', 1, 1, 1, 'openai.chat', 'openai.chat', '/e', 200, true, NULL, '2026-01-01 10:30Z');
		INSERT INTO usage_hourly SELECT '2026-01-01 10:00Z', 1, 1, 1, NULL, 'm', 'm', p, 'gemini', r, r, r, r, r, r, r, r, r, r, r, r, r, r, r, r, r
		  FROM (VALUES ('gemini.stream_generate', 2), ('gemini.generate', 3), ('openai.images_edit', 5), ('openai.chat', 7)) v(p, r);
		INSERT INTO task_submission_receipts (request_id, public_id, plugin_key, kind, user_id, api_key_id, group_id, account_id, model, protocol)
		VALUES ('t1', 'p1', 'acme', 'video', 1, 1, 1, 1, 'm', 'openai.images_edit');
		INSERT INTO async_tasks (public_id, plugin_key, kind, upstream_ref_id, user_id, api_key_id, group_id, account_id, model, protocol,
		    usage_log_id, snapshot_id_paths, next_check_at, deadline_at)
		SELECT 'p1', 'acme', 'video', 'r1', 1, 1, 1, 1, 'm', 'gemini.stream_generate', id, '[]', now(), now() FROM usage_logs WHERE request_id = 'u1'`)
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

// The failure policy, its history and sticky rules are renamed in place;
// a converter choice of an old id gives way to the new id's own choice,
// made or waiting on a version, and is renamed where there is none.
func TestMigration0132MergesConfiguration(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpointConfig(m)
	m.migrateFirst()

	require.Equal(t, `["gemini.generate"]`, m.read(`SELECT value #>> '{retry_rules,0,match,protocols}' FROM settings WHERE key = 'failure_policy'`))
	require.Equal(t, "3", m.read(`SELECT value ->> 'revision' FROM settings WHERE key = 'failure_policy'`))
	require.Equal(t, `["openai.images"]`, m.read(`SELECT value #>> '{policies,0,account_rules,0,match,protocols}' FROM settings WHERE key = 'failure_policy_history'`))
	require.Equal(t, `{"models": ["m"], "protocols": ["openai.images", "openai.chat"]}`, m.read(`SELECT match::text FROM sticky_rules WHERE name = 's'`))
	require.Equal(t, "gemini.generate inbound moved, openai.images inbound kept",
		m.rows(`SELECT protocol || ' ' || side || ' ' || provider_plugin_key FROM protocol_converter_choices`))
	require.Equal(t, `{"openai.images/inbound": "keep", "gemini.generate/inbound": "replace"}`,
		m.read(`SELECT converter_choices::text FROM plugin_versions WHERE plugin_key = 'acme'`))
}

// Usage records are rewritten, and rollup rows meeting on one key once
// renamed are summed into one, without marking their hour for a recount.
func TestMigration0132MergesUsage(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpointUsage(m)
	marks := m.read(`SELECT count(*)::text FROM usage_hourly_dirty`)
	m.migrateFirst()

	require.Equal(t, "u1 gemini.generate anthropic.messages [\"gemini.generate\", \"anthropic.messages\"], u2 anthropic.messages openai.images -, u3 openai.chat openai.chat -",
		m.rows(`SELECT request_id || ' ' || protocol || ' ' || upstream_protocol || ' ' || coalesce((conversion -> 'hops')::text, '-') FROM usage_logs`))
	require.Equal(t, "gemini.generate 5 5.00, openai.chat 7 7.00, openai.images 5 5.00",
		m.rows(`SELECT protocol || ' ' || requests || ' ' || to_char(total_cost, 'FM0.00') FROM usage_hourly`))
	require.Equal(t, "5 5 5 5 5 5 5 5 5 5 5 5 5 5 5", m.read(`SELECT concat_ws(' ', success, input_tokens, output_tokens, cache_read_tokens,
		cache_write_tokens, standard_cost, prompt_rows, prompt_tokens, anomalous_rows, estimated_rows, estimated_cost,
		latency_sum, latency_rows, first_token_sum, first_token_rows) FROM usage_hourly WHERE protocol = 'gemini.generate'`))
	require.Equal(t, marks, m.read(`SELECT count(*)::text FROM usage_hourly_dirty`))
	require.Equal(t, "true", m.read(`SELECT (tgenabled = 'O')::text FROM pg_trigger WHERE tgname = 'usage_hourly_mark_update'`))
	require.Equal(t, "gemini.generate", m.read(`SELECT protocol FROM async_tasks`))
	require.Equal(t, "openai.images", m.read(`SELECT protocol FROM task_submission_receipts`))
}

// A second run changes nothing, and no old id is left anywhere.
func TestMigration0132Idempotent(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpoints(m)
	m.migrateFirst()
	state := endpointsState(m)
	require.NotRegexp(t, `openai\.images_edit|gemini\.stream_generate`, state)
	m.rerun()
	require.Equal(t, state, endpointsState(m))
}

// readEndpointsPrecheck runs the precheck script: the old_ids counts by
// subject, and every other line as "section subject account field models
// has gains rows" with "-" for NULL.
func readEndpointsPrecheck(m *migrationDB) (counts map[string]int64, lines []string) {
	m.t.Helper()
	script, err := os.ReadFile(endpointsPrecheck)
	require.NoError(m.t, err)
	rows, err := m.db.SQL.QueryContext(m.ctx, string(script))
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
// a list holding one id of a pair, the converter choices it drops or
// moves, and the types declaring one endpoint of a merged protocol.
func TestProtocolEndpointsPrecheck(t *testing.T) {
	m := newMigrationDB(t, endpointsMigration)
	seedEndpoints(m)
	counts, lines := readEndpointsPrecheck(m)
	require.Equal(t, map[string]int64{"accounts.protocols": 1, "accounts.extra_protocols": 2, "accounts.model_protocols": 1,
		"accounts.last_test_protocol": 1, "settings.failure_policy": 1, "settings.failure_policy_history": 1, "sticky_rules.match": 1,
		"protocol_converter_choices.protocol": 2, "plugin_versions.converter_choices": 1, "async_tasks.protocol": 1,
		"task_submission_receipts.protocol": 1, "usage_hourly.protocol": 2, "usage_logs.protocol|upstream_protocol": 2}, counts)
	require.Equal(t, []string{
		"converter_choice gemini.stream_generate/inbound - renamed - moved - 0",
		"converter_choice openai.images_edit/inbound - dropped - old kept 0",
		"one_endpoint_type acme/key - openai - images_generations images_edits 3",
		"one_of_pair - both model_protocols[0] m1 gemini.stream_generate gemini.generate 0",
		"one_of_pair - open extra_protocols - openai.images_edit openai.images 0",
	}, lines)

	m.migrateFirst()
	counts, _ = readEndpointsPrecheck(m)
	for subject, n := range counts {
		require.Zero(t, n, subject)
	}
}
