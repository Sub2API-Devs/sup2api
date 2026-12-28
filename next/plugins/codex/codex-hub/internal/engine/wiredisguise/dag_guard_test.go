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
		"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim": true,
		"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona":   true,
	}
	allowedExternal := map[string]bool{
		"github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1":       true,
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
					if depth := maxBlockNesting(x.Body, 0); depth > 3 {
						t.Errorf("%s:%d: func %s has max nesting %d (must be <= 3)", name, startLine, x.Name.Name, depth)
					}
				}
			case *ast.FuncLit:
				if x.Body != nil {
					if depth := maxBlockNesting(x.Body, 0); depth > 3 {
						pos := fset.Position(x.Pos())
						t.Errorf("%s:%d: closure has max nesting %d (must be <= 3)", name, pos.Line, depth)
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

func maxBlockNesting(node ast.Node, cur int) int {
	if node == nil {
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
	checkExprs := func(next int, exprs ...ast.Node) {
		for _, root := range exprs {
			if root == nil {
				continue
			}
			ast.Inspect(root, func(n ast.Node) bool {
				if fl, ok := n.(*ast.FuncLit); ok {
					if d := maxBlockNesting(fl, next); d > best {
						best = d
					}
					return false
				}
				return true
			})
		}
	}
	switch s := node.(type) {
	case *ast.BlockStmt:
		checkList(s.List, cur)
	case *ast.FuncLit:
		next := cur + 1
		if next > best {
			best = next
		}
		if d := maxBlockNesting(s.Body, next); d > best {
			best = d
		}
	case *ast.IfStmt:
		next := cur + 1
		if next > best {
			best = next
		}
		checkExprs(cur, s.Init, s.Cond)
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
		checkExprs(cur, s.Init, s.Cond, s.Post)
		if d := maxBlockNesting(s.Body, cur+1); d > best {
			best = d
		}
	case *ast.RangeStmt:
		checkExprs(cur, s.Key, s.Value, s.X)
		if d := maxBlockNesting(s.Body, cur+1); d > best {
			best = d
		}
	case *ast.SwitchStmt:
		checkExprs(cur, s.Init, s.Tag)
		if s.Body != nil {
			checkList(s.Body.List, cur+1)
		}
	case *ast.TypeSwitchStmt:
		checkExprs(cur, s.Init, s.Assign)
		if s.Body != nil {
			checkList(s.Body.List, cur+1)
		}
	case *ast.CaseClause:
		for _, e := range s.List {
			checkExprs(cur, e)
		}
		checkList(s.Body, cur)
	default:
		checkExprs(cur, s)
	}
	return best
}
