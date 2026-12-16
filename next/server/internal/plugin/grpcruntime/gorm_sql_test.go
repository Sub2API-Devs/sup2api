package grpcruntime

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/migrations"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/grants"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/gormtest"
)

// The SQL of the runtime statements built with GORM (see package gormtest).

func TestSQLRuntimeSettings(t *testing.T) {
	gormtest.Assert(t, func(db *gorm.DB) *gorm.DB {
		var row settingsRecord
		return pluginSettings(db, "demo").Take(&row)
	})
}

// Every plugins column a grant snapshot reads (pluginSettings) must raise
// the authorization revision when it changes: it is one of the columns in
// the WHEN clause of 0136's plugin_auth_revision_update trigger. A column
// read but not covered would leave reconcile passes on a stale snapshot.
func TestRuntimeSettingsColumnsRaiseTheRevision(t *testing.T) {
	sql, _, err := gormtest.Build(func(db *gorm.DB) *gorm.DB {
		var row settingsRecord
		return pluginSettings(db, "demo").Take(&row)
	})
	if err != nil {
		t.Fatal(err)
	}
	sel := regexp.MustCompile(`^SELECT (.+?) FROM "plugins" `).FindStringSubmatch(sql)
	if sel == nil {
		t.Fatalf("unexpected settings statement: %s", sql)
	}
	var read []string
	for _, col := range strings.Split(strings.TrimSuffix(sel[1], ", "+grants.RevisionColumn), ", ") {
		read = append(read, strings.TrimSpace(col))
	}
	mig, err := fs.ReadFile(migrations.FS, "0136_plugin_auth_revisions.sql")
	if err != nil {
		t.Fatal(err)
	}
	var covered []string
	for _, m := range regexp.MustCompile(`OLD\.(\w+) IS DISTINCT FROM NEW\.(\w+)`).FindAllStringSubmatch(string(mig), -1) {
		if m[1] != m[2] {
			t.Fatalf("trigger compares %s with %s", m[1], m[2])
		}
		covered = append(covered, m[1])
	}
	slices.Sort(read)
	slices.Sort(covered)
	if !slices.Equal(read, covered) {
		t.Fatalf("pluginSettings reads plugins columns %v; 0136's trigger raises the revision on %v", read, covered)
	}
}
