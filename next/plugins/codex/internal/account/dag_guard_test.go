package account

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestAccountPackageDAGAndLineLimits(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	prodFiles := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		prodFiles++
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		lines := bytes.Count(raw, []byte{'\n'})
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			lines++
		}
		if lines >= 380 {
			t.Errorf("%s has %d lines, must be strictly < 380", name, lines)
		}

		f, err := parser.ParseFile(fset, name, raw, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == "os/exec" || p == "crypto/tls" {
				t.Errorf("%s imports forbidden package %q", name, p)
			}
			if strings.HasPrefix(p, "github.com/Sub2API-Devs/sup2api/next/plugins/codex/") {
				if p != "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim" &&
					p != "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona" {
					t.Errorf("%s violates DAG by importing internal package %q", name, p)
				}
			}
		}
	}
	if prodFiles == 0 {
		t.Fatal("no production .go files scanned")
	}
}
