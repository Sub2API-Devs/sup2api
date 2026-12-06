package control

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/gateway/internal/pluginblob"
)

// packageStore is a Store on a database of its own, whose public schema has
// none of the core's tables until the test creates them.
func packageStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	admin := openTestDB(t, dsn)
	name := fmt.Sprintf("shell_pkgs_%d", time.Now().UnixNano())
	if err := admin.Exec("CREATE DATABASE " + quoteIdent(name)).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Exec("DROP DATABASE " + quoteIdent(name) + " WITH (FORCE)") })
	own := dsn + " dbname=" + name
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + name
		own = u.String()
	}
	return &Store{DB: openTestDB(t, own), Cluster: "packages"}
}

func pkgSum(c byte) string { return strings.Repeat(string(c), 64) }

// The core's plugin_versions as far as the gateway reads it, before and
// after core migration 0127 (artifacts).
const (
	pluginVersionsDDL = `CREATE TABLE public.plugin_versions (
		plugin_key varchar(30) NOT NULL, version varchar(50) NOT NULL,
		package_sha256 varchar(64) NOT NULL, PRIMARY KEY (plugin_key, version))`
	pluginVersionArtifactsDDL = `ALTER TABLE plugin_versions ADD COLUMN IF NOT EXISTS artifacts jsonb`
)

func execAll(t *testing.T, s *Store, statements ...string) {
	t.Helper()
	for _, q := range statements {
		if err := s.DB.Exec(q).Error; err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func assertReferenced(t *testing.T, s *Store, want map[string]bool) {
	t.Helper()
	ctx := context.Background()
	got, err := s.ReferencedPackages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for sum, referenced := range want {
		if got[sum] != referenced {
			t.Fatalf("ReferencedPackages[%s…] = %v, want %v (all: %v)", sum[:4], got[sum], referenced, got)
		}
		one, err := s.packageReferenced(ctx, sum)
		if err != nil || one != referenced {
			t.Fatalf("packageReferenced(%s…) = %v %v, want %v", sum[:4], one, err, referenced)
		}
	}
}

// A package a version names only through plugin_versions.artifacts (the
// package of a platform other than the installing node's) is referenced:
// other nodes may read it and the package GC keeps it. A core database
// without that column (a core before migration 0127), or without any plugin
// table, falls back to package_sha256 alone, without an error.
func TestPostgresReferencedPackagesWithAndWithoutArtifacts(t *testing.T) {
	s := packageStore(t)
	ref, arm, gone := pkgSum('a'), pkgSum('b'), pkgSum('c')

	// No plugin tables at all: nothing referenced, no error.
	assertReferenced(t, s, map[string]bool{ref: false, arm: false})

	// An older core: plugin_versions without artifacts.
	execAll(t, s, pluginVersionsDDL,
		`INSERT INTO plugin_versions VALUES ('codex', '0.3.2', '`+ref+`')`)
	assertReferenced(t, s, map[string]bool{ref: true, arm: false, gone: false})

	// Migration 0127: the arm64 package is named by the artifacts only (in
	// upper case: digests compare case-insensitively); a version without
	// artifacts (NULL) still counts by its package.
	execAll(t, s, pluginVersionArtifactsDDL,
		`UPDATE plugin_versions SET artifacts = '{"linux-amd64": {"url": "u", "sha256": "`+ref+`", "size": 1}, "linux-arm64": {"url": "u", "sha256": "`+strings.ToUpper(arm)+`", "size": 1}}'`,
		`INSERT INTO plugin_versions (plugin_key, version, package_sha256) VALUES ('mailer', '0.1.0', '`+pkgSum('d')+`')`,
		// Artifacts that are not an object (JSON null, an array) list
		// nothing and do not fail the queries.
		`INSERT INTO plugin_versions (plugin_key, version, package_sha256, artifacts) VALUES ('mailer', '0.0.9', '`+pkgSum('d')+`', 'null'), ('mailer', '0.0.8', '`+pkgSum('d')+`', '["`+gone+`"]')`)
	assertReferenced(t, s, map[string]bool{ref: true, arm: true, gone: false, pkgSum('d'): true})
	got, err := s.ReferencedPackages(context.Background())
	if err != nil || len(got) != 3 {
		t.Fatalf("with artifacts: %v %v", got, err)
	}

	// The package GC keeps every referenced package, the non-reference
	// platform's included, and removes the rest.
	dir := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	for _, sum := range []string{ref, arm, gone} {
		p := filepath.Join(dir, sum[:2], sum)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(sum), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	blobs := &pluginblob.Store{Dir: dir}
	if n, err := blobs.GC(got, time.Hour); err != nil || n != 1 {
		t.Fatalf("GC removed %d: %v", n, err)
	}
	for sum, kept := range map[string]bool{ref: true, arm: true, gone: false} {
		if _, err := os.Stat(filepath.Join(dir, sum[:2], sum)); (err == nil) != kept {
			t.Fatalf("package %s… kept=%v: %v", sum[:4], kept, err)
		}
	}

	// A version removed takes its artifacts with it.
	execAll(t, s, `DELETE FROM plugin_versions WHERE plugin_key = 'codex'`)
	assertReferenced(t, s, map[string]bool{ref: false, arm: false})
}
