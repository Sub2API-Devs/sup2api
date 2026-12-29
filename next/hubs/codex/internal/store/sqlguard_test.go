package store_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg/sqlcheck"
)

const codexHubModule = "github.com/Sub2API-Devs/sup2api/next/hubs/codex"

// sqlPolicy allows no hand-written SQL anywhere in the module: the schema and migration DDL lives in subhub/store,
// so both allowlists are empty and must stay so.
var sqlPolicy = sqlcheck.Policy{
	Module:  codexHubModule,
	Raw:     map[string]string{},
	Dynamic: map[string]string{},
}

func TestStoreSQLRules(t *testing.T) {
	t.Setenv("GOWORK", "off")

	dir, err := sqlcheck.ModuleDir(".", codexHubModule)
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
	dir, err := sqlcheck.ModuleDir(".", codexHubModule)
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
			if d.Name() == "node_modules" || d.Name() == "dist" || (strings.HasPrefix(d.Name(), ".") && d.Name() != ".") {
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
