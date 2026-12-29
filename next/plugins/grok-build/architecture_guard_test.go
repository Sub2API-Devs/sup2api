package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	maxProdFileLines = 380
	maxBlockDepth    = 3
	maxStructFields  = 32
)

// allowedDirectDeps are the modules go.mod may require directly.
var allowedDirectDeps = []string{
	"github.com/Sub2API-Devs/sup2api/next/sdk",
	"github.com/Sub2API-Devs/sup2api/next/subhub-client",
	"github.com/tidwall/gjson",
	"google.golang.org/grpc",
	"google.golang.org/protobuf",
}

func TestDirectDependencies(t *testing.T) {
	raw, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	required, inBlock := 0, false
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSpace(line)
		switch {
		case line == "require (":
			inBlock = true
			continue
		case line == ")":
			inBlock = false
		case strings.HasPrefix(line, "require "):
			line = strings.TrimPrefix(line, "require ")
		case !inBlock:
			continue
		}
		name, _, isDep := strings.Cut(line, " ")
		if !isDep || strings.HasSuffix(line, "// indirect") {
			continue
		}
		required++
		if !slices.Contains(allowedDirectDeps, name) {
			t.Errorf("go.mod requires %s directly, allowed are %v", name, allowedDirectDeps)
		}
	}
	if required == 0 {
		t.Error("no direct dependency found in go.mod")
	}
}

// TestArchitectureGuard keeps the plugin thin: small files, flat functions,
// one internal package.
func TestArchitectureGuard(t *testing.T) {
	entries, err := os.ReadDir("internal")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "grokbuild" {
		t.Errorf("internal/ = %v, want the package grokbuild alone", entries)
	}
	checked := 0
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "ui" || d.Name() == "runtimes" || isNestedModule(path)) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		checked++
		checkProductionFile(t, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("no production file checked")
	}
}

func checkProductionFile(t *testing.T, path string) {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if lines := bytes.Count(src, []byte{'\n'}); lines > maxProdFileLines {
		t.Errorf("%s has %d lines, want at most %d", path, lines, maxProdFileLines)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if st, ok := n.(*ast.StructType); ok && st.Fields.NumFields() > maxStructFields {
			t.Errorf("%s: a struct with %d fields, want at most %d", fset.Position(st.Pos()), st.Fields.NumFields(), maxStructFields)
		}
		return true
	})
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if depth := maxBlockNesting(fn.Body, 0); depth > maxBlockDepth {
			t.Errorf("%s: %s nests %d deep, want at most %d", fset.Position(fn.Pos()), fn.Name.Name, depth, maxBlockDepth)
		}
	}
}

// isNestedModule reports whether dir is another Go module below this one, which
// has guards of its own.
func isNestedModule(dir string) bool {
	if dir == "." {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil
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
	case *ast.LabeledStmt:
		return maxBlockNesting(s.Stmt, cur)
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
	case *ast.SelectStmt:
		if s.Body != nil {
			checkList(s.Body.List, cur+1)
		}
	case *ast.CommClause:
		if s.Comm != nil {
			if d := maxBlockNesting(s.Comm, cur); d > best {
				best = d
			}
		}
		checkList(s.Body, cur)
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

func TestNestingIsCountedBehindLabels(t *testing.T) {
	const src = "package p\nfunc f() {\nouter:\n\tfor {\n\t\tfor {\n\t\t\tif true {\n\t\t\t\tif true {\n\t\t\t\t\tcontinue outer\n\t\t\t\t}\n\t\t\t}\n\t\t}\n\t}\n}\n"
	file, err := parser.ParseFile(token.NewFileSet(), "f.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	if depth := maxBlockNesting(file.Decls[0].(*ast.FuncDecl).Body, 0); depth != 4 {
		t.Errorf("nesting = %d, want 4", depth)
	}
}
