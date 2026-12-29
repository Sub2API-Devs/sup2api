package store_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg/sqlcheck"
)

const subhubModule = "github.com/Sub2API-Devs/sup2api/next/subhub"

// foreignDirs hold no Go code of this module.
var foreignDirs = []string{"rust-bridge", "web-kit", "plugin-ui", "node_modules", "dist", "vendor"}

// sqlPolicy enforces GORM query-builder safety across the entire subhub module:
// only the schema/migration bootstrap DDL helpers may execute raw SQL text.
var sqlPolicy = sqlcheck.Policy{
	Module: subhubModule,
	Raw: map[string]string{
		"store.BaseStore.ensureMigrationSchema": "DDL: advisory lock, CREATE SCHEMA IF NOT EXISTS, SET LOCAL search_path, and CREATE TABLE IF NOT EXISTS schema_migrations",
		"store.BaseStore.applyMigrationFile":    "DDL: advisory lock, SET LOCAL search_path, and versioned SQL migration execution",
	},
	Dynamic: map[string]string{
		"store.BaseStore.applyMigrationFile": "DDL: executes the *.sql migration scripts the Hub embeds",
	},
}

func TestStoreSQLRules(t *testing.T) {
	t.Setenv("GOWORK", "off")

	dir, err := sqlcheck.ModuleDir(".", subhubModule)
	if err != nil {
		t.Fatal(err)
	}
	findings, err := sqlcheck.New(sqlPolicy).Scan(dir, "./...")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		t.Error(f)
	}
}

func TestNoPgxImports(t *testing.T) {
	dir, err := sqlcheck.ModuleDir(".", subhubModule)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if slices.Contains(foreignDirs, d.Name()) || (strings.HasPrefix(d.Name(), ".") && d.Name() != ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		checked++
		af, pErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if pErr != nil {
			t.Fatalf("parse %s: %v", path, pErr)
		}
		for _, imp := range af.Imports {
			impPath, uErr := strconv.Unquote(imp.Path.Value)
			if uErr != nil {
				t.Fatalf("unquote import %s: %v", imp.Path.Value, uErr)
			}
			if impPath == "github.com/jackc/pgx" || strings.HasPrefix(impPath, "github.com/jackc/pgx/") {
				rel, _ := filepath.Rel(dir, path)
				t.Errorf("%s imports forbidden pgx package %q; use runtime-contract/gormpg only", filepath.ToSlash(rel), impPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
	if checked == 0 {
		t.Fatal("TestNoPgxImports inspected 0 .go files")
	}
}
