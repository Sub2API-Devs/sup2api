package migrations_test

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"database/sql"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

const (
	adaptedMigration = "0130_adapted_to_extra_protocols.sql"
	// The scripts of the release that go with the migration.
	adaptedPrecheck = "../../../deploy/rollback/extra-protocols-precheck.sql"
	adaptedRollback = "../../../deploy/rollback/extra-protocols-rollback.sql"
)

// newAdaptedDB stops before 0132: 0130 itself writes openai.images_edit
// (codex adapted it), which 0132 renames, and the rollback and rerun
// tests compare what 0130 alone writes.
func newAdaptedDB(t *testing.T) *migrationDB {
	return newMigrationDB(t, adaptedMigration).upTo(migrationBefore(t, endpointsMigration))
}

// adaptedType is an account type as the cores on both sides of 0130 see it:
// the protocols it declares, and those it adapted before (protocols of its
// own platform then, protocols it does not declare now).
type adaptedType struct {
	plugin, id string
	declared   []string
	adapted    []string
}

var adaptedTypes = []adaptedType{
	{"codex", "codex_oauth", []string{"openai.responses"}, []string{"openai.chat", "openai.images", "openai.images_edit"}},
	{"codex", "codex_device", []string{"openai.responses"}, []string{"openai.chat", "openai.images", "openai.images_edit"}},
	{"azure_openai", "azure_deployment", []string{"openai.chat"}, []string{"openai.responses"}},
	// Types the migration leaves alone.
	{"azure_openai", "azure_v1", []string{"openai.chat", "openai.responses"}, nil},
	{"acme", "codex_oauth", []string{"openai.responses"}, nil},
}

// crossProtocol is a protocol of another platform: a conversion before and
// after.
const crossProtocol = "anthropic.messages"

// adaptedAccount is an account's protocol binding as stored.
type adaptedAccount struct {
	ID        int64                    `json:"id"`
	Name      string                   `json:"name"`
	Plugin    string                   `json:"plugin"`
	Type      string                   `json:"type"`
	Protocols []string                 `json:"protocols"`
	Extra     []string                 `json:"extra"`
	Rules     []core.ModelProtocolRule `json:"rules"`
}

func (a adaptedAccount) kind(t *testing.T) adaptedType {
	t.Helper()
	i := slices.IndexFunc(adaptedTypes, func(k adaptedType) bool { return k.plugin == a.Plugin && k.id == a.Type })
	require.GreaterOrEqual(t, i, 0, "account %s has no type", a.Name)
	return adaptedTypes[i]
}

// servedBefore is what the core before protocol 3 answered (protocol_rules.go
// before design #25): an adapted protocol is one of the type's own, so the
// account's protocols restrict it and a rule does not replace that; only a
// protocol of another platform is a conversion, served for the models a
// rule lists it for.
func (a adaptedAccount) servedBefore(k adaptedType, model, protocol string) bool {
	rule, listed := a.rule(model)
	cross := protocol == crossProtocol
	switch {
	case listed && !slices.Contains(rule, protocol):
		return false
	case !listed && cross:
		return false
	case !cross && a.Protocols != nil && !slices.Contains(a.Protocols, protocol):
		return false
	}
	return true
}

// servedAfter is what the scheduler of this core answers.
func (a adaptedAccount) servedAfter(k adaptedType, model, protocol string) bool {
	_, ok := core.NewProtocolRules(a.Protocols, a.Extra, a.Rules).Serves(model, protocol, !slices.Contains(k.declared, protocol))
	return ok
}

// rule is the protocols of the rule covering model, by name else "*".
func (a adaptedAccount) rule(model string) (protocols []string, listed bool) {
	for _, name := range []string{model, core.OtherModels} {
		for _, r := range a.Rules {
			if slices.Contains(r.Models, name) {
				return r.Protocols, true
			}
		}
	}
	return nil, false
}

// served is every (account, model, protocol) with whether it is served, by
// the rules of the core serves stands for.
func served(t *testing.T, accounts []adaptedAccount, serves func(adaptedAccount, adaptedType, string, string) bool) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, a := range accounts {
		k := a.kind(t)
		for _, model := range []string{"gpt-5", "gpt-5-mini", "unlisted"} {
			for _, protocol := range slices.Concat(k.declared, k.adapted, []string{crossProtocol}) {
				out[fmt.Sprintf("%s %s %s", a.Name, model, protocol)] = serves(a, k, model, protocol)
			}
		}
	}
	return out
}

func readAdaptedAccounts(m *migrationDB) (out []adaptedAccount) {
	m.t.Helper()
	raw := m.read(`SELECT jsonb_agg(jsonb_build_object('id', id, 'name', name, 'plugin', plugin_key, 'type', type,
		'protocols', to_jsonb(protocols), 'extra', to_jsonb(extra_protocols), 'rules', model_protocols) ORDER BY id)::text FROM accounts`)
	require.NoError(m.t, json.Unmarshal([]byte(raw), &out))
	return out
}

func (m *migrationDB) account(name string) adaptedAccount {
	m.t.Helper()
	all := readAdaptedAccounts(m)
	i := slices.IndexFunc(all, func(a adaptedAccount) bool { return a.Name == name })
	require.GreaterOrEqual(m.t, i, 0, "no account %s", name)
	return all[i]
}

// seedAdaptedAccounts makes, for every type, an account of each combination
// of a protocols value and a model_protocols value built from the type's
// own protocols; some of them deleted. Names are <type index>-<protocols
// index>-<rules index>.
func seedAdaptedAccounts(m *migrationDB) {
	m.t.Helper()
	var values []string
	for ti, k := range adaptedTypes {
		own := slices.Concat(k.declared, k.adapted)
		last := own[len(own)-1] // an adapted protocol where the type has one
		protocols := []string{"NULL", "'{}'", pgArray(k.declared), pgArray(own), pgArray([]string{last}), pgArray(own[:len(own)-1])}
		rules := []string{
			`[]`,
			rulesJSON("gpt-5", own),
			rulesJSON("gpt-5", []string{last}),
			rulesJSON("gpt-5", []string{last, crossProtocol}),
			rulesJSON("*", []string{last}, "gpt-5", k.declared),
			rulesJSON("gpt-5,gpt-5-mini", []string{crossProtocol}, "*", own),
		}
		for pi, p := range protocols {
			for ri, r := range rules {
				deleted := "NULL"
				if (pi+ri)%5 == 4 {
					deleted = "now()"
				}
				values = append(values, fmt.Sprintf(`('%d-%d-%d', '%s', '%s', '', %s, '%s', %s)`, ti, pi, ri, k.plugin, k.id, p, r, deleted))
			}
		}
	}
	m.exec(`INSERT INTO accounts (name, plugin_key, type, credentials_enc, protocols, model_protocols, deleted_at) VALUES ` + strings.Join(values, ","))
}

func pgArray(in []string) string { return `'{` + strings.Join(in, ",") + `}'` }

// rulesJSON is model_protocols from pairs of comma-separated models and
// their protocols.
func rulesJSON(pairs ...any) string {
	var rules []core.ModelProtocolRule
	for i := 0; i < len(pairs); i += 2 {
		rules = append(rules, core.ModelProtocolRule{Models: strings.Split(pairs[i].(string), ","), Protocols: pairs[i+1].([]string)})
	}
	b, _ := json.Marshal(rules)
	return string(b)
}

func accountsState(m *migrationDB) string {
	return m.read(`SELECT jsonb_agg(to_jsonb(a) ORDER BY id)::text FROM accounts a`)
}

// 0130 moves the protocols a type adapted into extra_protocols so that every
// account serves the same (model, protocol) pairs after it as before, and a
// rerun judges no account twice.
func TestMigration0130KeepsWhatAccountsServe(t *testing.T) {
	m := newAdaptedDB(t)
	seedAdaptedAccounts(m)
	// The counterexample of the review: chat is closed by protocols, and the
	// rule of gpt-5 lists it. Before, gpt-5 was not served on chat.
	m.exec(`INSERT INTO accounts (name, plugin_key, type, credentials_enc, protocols, model_protocols) VALUES
		('review', 'codex', 'codex_oauth', '', '{openai.responses}', '[{"models":["gpt-5"],"protocols":["openai.chat","openai.responses"]}]'),
		('emptied', 'codex', 'codex_oauth', '', '{openai.responses}', '[{"models":["gpt-5"],"protocols":["openai.chat","openai.images"]}]'),
		('open', 'codex', 'codex_device', '', NULL, '[{"models":["gpt-5"],"protocols":["openai.chat"]}]'),
		('part', 'codex', 'codex_oauth', '', '{openai.images_edit,openai.responses,openai.chat}', '[]')`)
	before := readAdaptedAccounts(m)
	want := served(t, before, adaptedAccount.servedBefore)
	open := 0
	for _, ok := range want {
		if ok {
			open++
		}
	}
	require.Greater(t, open, 100, "the fixture serves too little to tell")
	require.Greater(t, len(want)-open, 100, "the fixture closes too little to tell")

	m.migrateFirst()
	after := readAdaptedAccounts(m)
	require.Equal(t, want, served(t, after, adaptedAccount.servedAfter))

	review := m.account("review")
	require.Equal(t, []string{"openai.responses"}, review.Protocols)
	require.Empty(t, review.Extra)
	require.Equal(t, []core.ModelProtocolRule{{Models: []string{"gpt-5"}, Protocols: []string{"openai.responses"}}}, review.Rules)
	require.Equal(t, []core.ModelProtocolRule{{Models: []string{"gpt-5"}, Protocols: []string{}}}, m.account("emptied").Rules,
		"an entry left without a protocol must stay: dropped, its model is served like an unlisted one")
	open0 := m.account("open")
	require.Nil(t, open0.Protocols)
	require.Equal(t, []string{"openai.chat", "openai.images", "openai.images_edit"}, open0.Extra)
	require.Equal(t, []string{"openai.chat"}, open0.Rules[0].Protocols)
	part := m.account("part")
	require.Equal(t, []string{"openai.responses"}, part.Protocols)
	require.Equal(t, []string{"openai.chat", "openai.images_edit"}, part.Extra)

	// Accounts of other types are untouched, and no protocol a type does
	// not declare is left in protocols.
	for i, a := range after {
		k := a.kind(t)
		if k.adapted == nil {
			require.Equal(t, before[i], a)
			continue
		}
		for _, p := range a.Protocols {
			require.Contains(t, k.declared, p, "account %s", a.Name)
		}
	}
	require.Equal(t, m.read(`SELECT count(*)::text FROM accounts WHERE (plugin_key, type) IN
		(('codex','codex_oauth'),('codex','codex_device'),('azure_openai','azure_deployment'))`),
		m.read(`SELECT count(*)::text FROM accounts_protocols_backup_0130`))

	// A rerun moves an account once: what was saved on it since stays. Only
	// an account without a backup row is judged, as the old core read it
	// (the next upgrade after a rollback).
	m.exec(`UPDATE accounts SET extra_protocols = '{}', protocols = '{openai.responses}' WHERE name = 'open';
		INSERT INTO accounts (name, plugin_key, type, credentials_enc) VALUES ('later', 'codex', 'codex_oauth', '')`)
	m.rerun()
	require.Empty(t, m.account("open").Extra)
	require.Equal(t, []string{"openai.chat", "openai.images", "openai.images_edit"}, m.account("later").Extra)
	state := accountsState(m)
	m.rerun()
	require.Equal(t, state, accountsState(m))
}

// The rollback script brings every account back to what it was when 0130
// ran, whatever was saved since, and lets the next upgrade move them again.
func TestMigration0130Rollback(t *testing.T) {
	m := newAdaptedDB(t)
	seedAdaptedAccounts(m)
	before := accountsState(m)
	rollback, err := os.ReadFile(adaptedRollback)
	require.NoError(t, err)

	// Nothing to undo before the migration: the script fails as a whole.
	conn, err := m.db.SQL.Conn(m.ctx)
	require.NoError(t, err)
	_, err = conn.ExecContext(m.ctx, string(rollback))
	require.ErrorContains(t, err, "accounts_protocols_backup_0130")
	_, err = conn.ExecContext(m.ctx, `ROLLBACK`)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	require.Equal(t, before, accountsState(m))

	m.migrateFirst()
	migrated := accountsState(m)
	require.NotEqual(t, before, migrated)
	m.exec(`UPDATE accounts SET extra_protocols = '{anthropic.messages}', protocols = '{}', model_protocols = '[]' WHERE name IN ('0-0-0', '0-3-1', '2-2-4');
		UPDATE accounts SET extra_protocols = '{anthropic.messages}' WHERE name = '3-0-0'`)

	m.exec(string(rollback))
	require.Equal(t, before, accountsState(m))
	require.Equal(t, "0", m.read(`SELECT count(*)::text FROM pg_tables WHERE tablename = 'accounts_protocols_backup_0130'`))

	require.Equal(t, []string{adaptedMigration}, m.migrate(), "the next upgrade must run the migration again")
	require.Equal(t, migrated, accountsState(m))
}

// precheckRow is a line of the precheck script.
type precheckRow struct {
	section, account, accountType, state, now, extra, after, models, adapted string
	accounts                                                                 int64
}

func readPrecheck(m *migrationDB) (out []precheckRow) {
	m.t.Helper()
	script, err := os.ReadFile(adaptedPrecheck)
	require.NoError(m.t, err)
	rows, err := m.db.SQL.QueryContext(m.ctx, string(script))
	require.NoError(m.t, err)
	defer rows.Close()
	for rows.Next() {
		var r precheckRow
		var id any
		require.NoError(m.t, rows.Scan(&r.section, &id, text(&r.account), &r.accountType, text(&r.state),
			text(&r.now), text(&r.extra), text(&r.after), text(&r.models), number(&r.accounts), text(&r.adapted)))
		out = append(out, r)
	}
	require.NoError(m.t, rows.Err())
	return out
}

// The precheck script, run before the upgrade, says what 0130 then does:
// what each account gets, the entries it leaves empty, and the types of
// other plugins it cannot know.
func TestExtraProtocolsPrecheckForetellsMigration0130(t *testing.T) {
	m := newAdaptedDB(t)
	seedAdaptedAccounts(m)
	m.exec(`INSERT INTO plugins (key, name, status, active_version) VALUES ('acme', '{}', 'enabled', '1.0.0'), ('codex', '{}', 'enabled', '0.9.0'), ('plain', '{}', 'enabled', '1.0.0');
		INSERT INTO plugin_versions (plugin_key, version, manifest, manifest_hash, package_sha256, package_size, signature_status) VALUES
		('acme', '1.0.0', '{"accountTypes":[{"id":"codex_oauth","platforms":[{"platform":"openai","endpoints":["responses"],"adapted":{"chat_completions":{},"images_generations":{"model":"m"}}}]},{"id":"native","platforms":[{"platform":"openai","endpoints":["responses"]}]}]}', 'h', 's', 1, 'unsigned'),
		('acme', '0.9.0', '{"accountTypes":[{"id":"old","platforms":[{"platform":"openai","endpoints":["responses"],"adapted":{"chat_completions":{}}}]}]}', 'h', 's', 1, 'unsigned'),
		('codex', '0.9.0', '{"accountTypes":[{"id":"codex_oauth","platforms":[{"platform":"openai","endpoints":["responses"],"adapted":{"chat_completions":{}}}]}]}', 'h', 's', 1, 'unsigned'),
		('plain', '1.0.0', '{"key":"plain"}', 'h', 's', 1, 'unsigned')`)
	report := readPrecheck(m)
	m.migrateFirst()

	list := func(in []string) string {
		if in == nil {
			return "all"
		}
		return strings.Join(in, " ")
	}
	var moved, emptied, unknown []precheckRow
	for _, a := range readAdaptedAccounts(m) {
		k := a.kind(t)
		if k.adapted == nil {
			continue
		}
		state := m.read(fmt.Sprintf(`SELECT CASE WHEN deleted_at IS NOT NULL THEN 'deleted' ELSE status END FROM accounts WHERE id = %d`, a.ID))
		row := precheckRow{account: a.Name, accountType: a.Plugin + "/" + a.Type, state: state}
		moved = append(moved, precheckRow{section: "moved", account: a.Name, accountType: row.accountType, state: state,
			extra: strings.Join(a.Extra, " "), after: list(a.Protocols)})
		for _, r := range a.Rules {
			if len(r.Protocols) == 0 {
				row.section, row.models = "emptied_entry", strings.Join(r.Models, " ")
				emptied = append(emptied, row)
			}
		}
	}
	require.NotEmpty(t, emptied)
	unknown = []precheckRow{{section: "unknown_type", accountType: "acme/codex_oauth", adapted: "chat_completions images_generations"}}

	require.NoError(t, m.db.SQL.QueryRowContext(m.ctx, `SELECT count(*) FROM accounts WHERE plugin_key = 'acme' AND deleted_at IS NULL`).Scan(&unknown[0].accounts))
	require.Positive(t, unknown[0].accounts)

	byKey := func(a, b precheckRow) int {
		return strings.Compare(a.section+a.accountType+a.account+a.models, b.section+b.accountType+b.account+b.models)
	}
	want := slices.Concat(moved, emptied, unknown)
	slices.SortFunc(want, byKey)
	for i := range report {
		report[i].now = "" // what the account had before: not in the migrated state
	}
	slices.SortFunc(report, byKey)
	require.Equal(t, want, report)
}

// text and number scan a column that may be NULL into its zero value.
func text(dst *string) sql.Scanner  { return nullable[string]{dst} }
func number(dst *int64) sql.Scanner { return nullable[int64]{dst} }

type nullable[T any] struct{ dst *T }

func (n nullable[T]) Scan(src any) error {
	var v sql.Null[T]
	err := v.Scan(src)
	*n.dst = v.V
	return err
}
