package moderation

import (
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// Migration 0016 drops the tables and columns of the similarity block and the
// verdict cache, idempotently, and keeps the rows of events and stats_hourly
// (cache_skipped, which the auditor rows still count, too): on a 0.16.0
// database with data in them it runs twice, and 0.16.1 writes and reads its
// records and statistics on the result.
func TestMigration0016DropsCacheAndSim(t *testing.T) {
	dsn, schema := pluginsdktest.NewSchema(t, "plg_moderation_t")
	pluginsdktest.ApplyMigrations(t, dsn, schema, migrationDir(t, func(n string) bool { return n < "0016" }))
	db := connect(t, dsn)
	for _, q := range []string{
		`INSERT INTO plg_moderation__events (user_id, mode, verdict, action, result, request_id, replayed, cached, sim_hit, sim_conflict)
			VALUES (1, 'observe', 'flag', 'allow', 'hit', 'old', true, true, true, true)`,
		`INSERT INTO plg_moderation__stats_hourly (hour, group_id, flow_id, stage, auditor_id, timing, audited, cache_skipped, replayed, sim_block)
			VALUES (date_trunc('hour', now()), 9, 0, 0, 4, 'post', 3, 2, 1, 1)`,
		`UPDATE plg_moderation__config_state SET cache_epoch = 5`,
		`INSERT INTO plg_moderation__sim_entries (scope, hit_id, shingles, residual_count, signature, expires_at)
			VALUES ('s', 'h', '\x00', 1, '\x00', now())`,
		`INSERT INTO plg_moderation__sim_stop_shingles (hash, df, source) VALUES (1, 1, 'df')`,
	} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatalf("%.60s: %v", q, err)
		}
	}
	only0016 := migrationDir(t, func(n string) bool { return strings.HasPrefix(n, "0016_") })
	pluginsdktest.ApplyMigrations(t, dsn, schema, only0016)
	pluginsdktest.ApplyMigrations(t, dsn, schema, only0016)

	for _, tbl := range []string{"sim_entries", "sim_negatives", "sim_stop_shingles"} {
		var gone bool
		if err := db.Raw(`SELECT to_regclass(?) IS NULL`, ident(schema, model.Prefix+tbl)).Row().Scan(&gone); err != nil || !gone {
			t.Fatalf("%s dropped = %v (%v)", tbl, gone, err)
		}
	}
	columns := func(tbl string) map[string]bool {
		t.Helper()
		var names []string
		if err := db.Raw(`SELECT column_name FROM information_schema.columns WHERE table_schema = ? AND table_name = ?`,
			schema, model.Prefix+tbl).Scan(&names).Error; err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, n := range names {
			out[n] = true
		}
		return out
	}
	for tbl, dropped := range map[string][]string{
		"events":       {"sim_hit", "sim_conflict", "replayed", "cached"},
		"stats_hourly": {"sim_block", "sim_review", "sim_shadow", "sim_conflict", "replayed"},
		"config_state": {"cache_epoch"},
	} {
		have := columns(tbl)
		for _, c := range dropped {
			if have[c] {
				t.Errorf("%s.%s is still there", tbl, c)
			}
		}
	}
	if !columns("stats_hourly")["cache_skipped"] || !columns("flow_groups")["sim_mode"] {
		t.Fatal("cache_skipped (auditor rows) and the bindings' sim_mode stay")
	}
	var idx int
	if err := db.Raw(`SELECT count(*) FROM pg_indexes WHERE schemaname = ? AND indexname LIKE '%sim%'`, schema).Row().Scan(&idx); err != nil || idx != 0 {
		t.Fatalf("%d similarity indexes left (%v)", idx, err)
	}

	// 0.16.1 on the result: the old rows are read, new ones written.
	var row model.Event
	if err := db.Select(eventColumns).Where("request_id = 'old'").Take(&row).Error; err != nil || eventOf(row).Result != ResultHit {
		t.Fatalf("old record = %+v (%v)", row, err)
	}
	rec := eventRec{At: time.Now().UTC(), RequestID: "new", UserID: 2, Result: ResultPass, Timing: TimingPost, KeepUntil: time.Now().Add(time.Hour)}
	r := rec.row()
	if err := db.Create(&r).Error; err != nil {
		t.Fatalf("insert a record: %v", err)
	}
	var st model.StatsHourly
	if err := db.Raw(`SELECT ` + statsColumns + ` FROM plg_moderation__stats_hourly`).Scan(&st).Error; err != nil || st.CacheSkipped != 2 {
		t.Fatalf("stats row = %+v (%v)", st, err)
	}
	var cs model.ConfigState
	if err := configState(db).Select("config_version").Take(&cs).Error; err != nil {
		t.Fatalf("config state: %v", err)
	}
}
