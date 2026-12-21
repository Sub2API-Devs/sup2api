package wiredisguise

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestWireDisguiseStatelessDAGAndLineLimits(t *testing.T) {
	allowedInternal := map[string]bool{
		"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim": true,
		"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona":   true,
	}
	allowedExternal := map[string]bool{
		"github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1":       true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride":      true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit": true,
		"github.com/tidwall/gjson":                                    true,
		"google.golang.org/grpc/codes":                                true,
		"google.golang.org/grpc/status":                               true,
	}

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
		if lines >= 360 {
			t.Errorf("%s has %d lines, must be strictly < 360", name, lines)
		}

		f, err := parser.ParseFile(fset, name, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == "sync" || p == "sync/atomic" || p == "os/exec" || p == "crypto/tls" || p == "net/http" {
				t.Errorf("%s imports forbidden stateful/network package %q", name, p)
			}
			if strings.Contains(p, ".") {
				if strings.HasPrefix(p, "github.com/Sub2API-Devs/sup2api/next/plugins/codex/") {
					if !allowedInternal[p] {
						t.Errorf("%s violates DAG by importing %q", name, p)
					}
				} else if !allowedExternal[p] {
					t.Errorf("%s imports disallowed external package %q", name, p)
				}
			}
		}

		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.GoStmt:
				pos := fset.Position(x.Pos())
				t.Errorf("%s:%d: goroutines are forbidden in stateless wiredisguise", name, pos.Line)
			case *ast.TypeSpec:
				if st, ok := x.Type.(*ast.StructType); ok && st.Fields != nil && len(st.Fields.List) > 30 {
					pos := fset.Position(x.Pos())
					t.Errorf("%s:%d: struct %s has %d flat fields (must be <= 30)", name, pos.Line, x.Name.Name, len(st.Fields.List))
				}
			case *ast.FuncDecl:
				startLine := fset.Position(x.Pos()).Line
				endLine := fset.Position(x.End()).Line
				if fnLines := endLine - startLine + 1; fnLines > 94 {
					t.Errorf("%s:%d: func %s has %d lines (must be <= 94)", name, startLine, x.Name.Name, fnLines)
				}
				if x.Body != nil {
					if depth := maxBlockNesting(x.Body, 0); depth > 4 {
						t.Errorf("%s:%d: func %s has max nesting %d (must be <= 4)", name, startLine, x.Name.Name, depth)
					}
				}
			}
			return true
		})
	}
	if prodFiles == 0 {
		t.Fatal("no production .go files scanned")
	}
}

func maxBlockNesting(stmt ast.Stmt, cur int) int {
	if stmt == nil {
		return cur
	}
	best := cur
	checkList := func(list []ast.Stmt, next int) {
		for _, s := range list {
			if d := maxBlockNesting(s, next); d > best {
				best = d
			}
		}
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		checkList(s.List, cur)
	case *ast.IfStmt:
		next := cur + 1
		if next > best {
			best = next
		}
		if d := maxBlockNesting(s.Body, next); d > best {
			best = d
		}
		// else-if chains stay at the same nesting level.
		if _, isElseIf := s.Else.(*ast.IfStmt); isElseIf {
			if d := maxBlockNesting(s.Else, cur); d > best {
				best = d
			}
		} else if d := maxBlockNesting(s.Else, next); d > best {
			best = d
		}
	case *ast.ForStmt:
		if d := maxBlockNesting(s.Body, cur+1); d > best {
			best = d
		}
	case *ast.RangeStmt:
		if d := maxBlockNesting(s.Body, cur+1); d > best {
			best = d
		}
	case *ast.SwitchStmt:
		if s.Body != nil {
			checkList(s.Body.List, cur+1)
		}
	case *ast.TypeSwitchStmt:
		if s.Body != nil {
			checkList(s.Body.List, cur+1)
		}
	case *ast.CaseClause:
		checkList(s.Body, cur)
	}
	return best
}
