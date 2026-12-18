package moderation

import (
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// Migration 0016 drops the similarity block's tables, indexes and columns
// and nothing of the exact verdict cache; it can run twice, and 0.16.1 reads
// the rows written before it and writes new ones.
func TestMigration0016DropsSim(t *testing.T) {
	dsn, schema := pluginsdktest.NewSchema(t, "plg_moderation_t")
	pluginsdktest.ApplyMigrations(t, dsn, schema, migrationDir(t, func(n string) bool { return n < "0016" }))
	db := connect(t, dsn)
	var before int64
	if err := db.Raw(`INSERT INTO plg_moderation__events (user_id, mode, verdict, action, result, keep_until, replayed, cached, sim_hit, sim_conflict)
		VALUES (7, 'observe', 'block', 'deny', 'hit', now() + interval '1 day', true, true, true, true) RETURNING id`).Row().Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO plg_moderation__stats_hourly (hour, group_id, flow_id, stage, auditor_id, timing, cache_skipped, replayed, sim_block)
			VALUES (date_trunc('hour', now()), 1, 1, 0, 0, 'post', 3, 2, 1)`,
		`INSERT INTO plg_moderation__sim_entries (scope, hit_id, shingles, residual_count, signature, expires_at)
			VALUES ('g:1', 'h1', '\x00', 1, '\x00', now() + interval '1 day')`,
		`INSERT INTO plg_moderation__sim_stop_shingles (hash, df, source) VALUES (42, 7, 'df')`,
		`UPDATE plg_moderation__config_state SET cache_epoch = 5 WHERE id = 1`,
	} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatalf("%.60s: %v", q, err)
		}
	}
	only0016 := migrationDir(t, func(n string) bool { return strings.HasPrefix(n, "0016_") })
	pluginsdktest.ApplyMigrations(t, dsn, schema, only0016)
	pluginsdktest.ApplyMigrations(t, dsn, schema, only0016)

	for _, table := range []string{"plg_moderation__sim_entries", "plg_moderation__sim_negatives", "plg_moderation__sim_stop_shingles"} {
		var gone bool
		if err := db.Raw(`SELECT to_regclass(?) IS NULL`, ident(schema, table)).Row().Scan(&gone); err != nil || !gone {
			t.Fatalf("%s dropped = %v (%v)", table, gone, err)
		}
	}
	column := func(table, name string) bool {
		t.Helper()
		var n int
		if err := db.Raw(`SELECT count(*) FROM information_schema.columns WHERE table_schema = ? AND table_name = ? AND column_name = ?`,
			schema, table, name).Row().Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	for table, names := range map[string][]string{
		"plg_moderation__events":       {"sim_hit", "sim_conflict"},
		"plg_moderation__stats_hourly": {"sim_block", "sim_review", "sim_shadow", "sim_conflict"},
	} {
		for _, name := range names {
			if column(table, name) {
				t.Fatalf("%s.%s left", table, name)
			}
		}
	}
	for table, names := range map[string][]string{
		"plg_moderation__events":        {"replayed", "cached"},
		"plg_moderation__stats_hourly":  {"replayed", "cache_skipped"},
		"plg_moderation__config_state":  {"cache_epoch"},
		"plg_moderation__flow_groups":   {"sim_mode"},
		"plg_moderation__flow_accounts": {"sim_mode"},
	} {
		for _, name := range names {
			if !column(table, name) {
				t.Fatalf("%s.%s dropped", table, name)
			}
		}
	}
	var simIdx int
	if err := db.Raw(`SELECT count(*) FROM pg_indexes WHERE schemaname = ? AND indexname LIKE '%sim%'`, schema).Row().Scan(&simIdx); err != nil || simIdx != 0 {
		t.Fatalf("%d sim indexes left (%v)", simIdx, err)
	}

	// 0.16.1 reads the old rows and writes new ones.
	var row model.Event
	if err := db.Select(eventColumns).Take(&row, before).Error; err != nil {
		t.Fatal(err)
	}
	if e := eventOf(row); e.Match != MatchExact || e.UserID != 7 {
		t.Fatalf("old record = %+v", e)
	}
	rec := eventRec{At: time.Now().UTC(), RequestID: "after-0016", UserID: 8, Timing: TimingPost}
	if err := db.Create(new(rec.row())).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`SELECT ` + statsColumns + ` FROM plg_moderation__stats_hourly`).Error; err != nil {
		t.Fatal(err)
	}
	var stats model.StatsHourly
	if err := db.Take(&stats).Error; err != nil || stats.CacheSkipped != 3 || stats.Replayed != 2 {
		t.Fatalf("stats = %+v (%v)", stats, err)
	}
	var epoch int64
	if err := configState(db).Select("cache_epoch").Row().Scan(&epoch); err != nil || epoch != 5 {
		t.Fatalf("cache_epoch = %d (%v)", epoch, err)
	}
}
