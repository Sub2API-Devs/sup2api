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
	"strconv"
	"strings"
	"testing"
)

const (
	codexModulePrefix   = "github.com/Sub2API-Devs/sup2api/next/plugins/codex"
	internalImportRoot  = codexModulePrefix + "/internal/"
	maxProdGoFileLines  = 380
	maxStructFlatFields = 32
	maxFuncBlockNesting = 3
)

// allowedInternalDAG defines the 4 isolated internal packages and their strict
// acyclic dependency allowlist. Any unexpected internal package or unlisted
// cross-package import fails the build guard.
var allowedInternalDAG = map[string][]string{
	"codexprim": {},
	"persona":   {"codexprim"},
	"account":   {"codexprim", "persona"},
	"codex":     {"codexprim", "persona", "account"},
}

func TestArchitectureGuardLineBudgetAndStrictDAG(t *testing.T) {
	verifyAcyclicAllowlist(t, allowedInternalDAG)

	entries, err := os.ReadDir("internal")
	if err != nil {
		t.Fatalf("read internal/: %v", err)
	}
	var gotPkgs []string
	for _, e := range entries {
		if !e.IsDir() {
			t.Errorf("unexpected file directly under internal/: %s", e.Name())
			continue
		}
		gotPkgs = append(gotPkgs, e.Name())
		if _, ok := allowedInternalDAG[e.Name()]; !ok {
			t.Errorf("unexpected internal package %q (must be one of the 4 isolated packages)", e.Name())
		}
	}
	if len(gotPkgs) != len(allowedInternalDAG) {
		t.Errorf("internal/ has %d packages (%v), want %d", len(gotPkgs), gotPkgs, len(allowedInternalDAG))
	}

	fset := token.NewFileSet()
	checkedFiles := 0
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "ui", "assets", "i18n", "runtimes":
				return filepath.SkipDir
			}
			if isNestedModule(path) {
				return filepath.SkipDir
			}
			if strings.HasPrefix(d.Name(), ".") && d.Name() != "." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		checkedFiles++
		rel := filepath.ToSlash(path)
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		lines := countLines(src)
		if lines >= maxProdGoFileLines {
			t.Errorf("%s has %d lines; every production .go file must be < %d lines", rel, lines, maxProdGoFileLines)
		}

		af, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.TypeSpec:
				st, ok := x.Type.(*ast.StructType)
				if ok && st.Fields != nil && len(st.Fields.List) > maxStructFlatFields {
					pos := fset.Position(x.Pos())
					t.Errorf("%s:%d: struct %s has %d flat fields in Fields.List (must be <= %d)", rel, pos.Line, x.Name.Name, len(st.Fields.List), maxStructFlatFields)
				}
			case *ast.FuncDecl:
				if x.Body != nil {
					if depth := maxBlockNesting(x.Body, 0); depth > maxFuncBlockNesting {
						pos := fset.Position(x.Pos())
						t.Errorf("%s:%d: func %s has max block nesting %d (must be <= %d)", rel, pos.Line, x.Name.Name, depth, maxFuncBlockNesting)
					}
				}
			case *ast.FuncLit:
				if x.Body != nil {
					if depth := maxBlockNesting(x.Body, 0); depth > maxFuncBlockNesting {
						pos := fset.Position(x.Pos())
						t.Errorf("%s:%d: closure has max block nesting %d (must be <= %d)", rel, pos.Line, depth, maxFuncBlockNesting)
					}
				}
			}
			return true
		})
		ownerPkg := ownerInternalPackage(rel)
		for _, imp := range af.Imports {
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote import %s: %v", rel, imp.Path.Value, err)
			}
			if impPath == "os/exec" || impPath == "crypto/tls" {
				t.Errorf("%s imports forbidden package %q", rel, impPath)
				continue
			}
			if !strings.HasPrefix(impPath, codexModulePrefix) {
				continue
			}
			if !strings.HasPrefix(impPath, internalImportRoot) {
				t.Errorf("%s imports non-internal module package %q", rel, impPath)
				continue
			}
			targetPkg := strings.TrimPrefix(impPath, internalImportRoot)
			if strings.Contains(targetPkg, "/") {
				t.Errorf("%s imports nested sub-package %q; internal packages must stay flat", rel, impPath)
				continue
			}
			if ownerPkg == "" {
				if targetPkg != "codex" {
					t.Errorf("entrypoint %s imports internal/%s directly; outer commands must only import internal/codex", rel, targetPkg)
				}
				continue
			}
			if targetPkg == ownerPkg {
				continue
			}
			if !slices.Contains(allowedInternalDAG[ownerPkg], targetPkg) {
				t.Errorf("%s (internal/%s) has forbidden cross-domain import internal/%s (allowed: %v)", rel, ownerPkg, targetPkg, allowedInternalDAG[ownerPkg])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
	if checkedFiles == 0 {
		t.Fatal("architecture guard inspected 0 production .go files")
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

func ownerInternalPackage(rel string) string {
	after, ok := strings.CutPrefix(rel, "internal/")
	if !ok {
		return ""
	}
	pkg, rest, hasSlash := strings.Cut(after, "/")
	if !hasSlash || strings.Contains(rest, "/") {
		return pkg
	}
	return pkg
}

func countLines(src []byte) int {
	if len(src) == 0 {
		return 0
	}
	n := bytes.Count(src, []byte{'\n'})
	if src[len(src)-1] != '\n' {
		n++
	}
	return n
}

func verifyAcyclicAllowlist(t *testing.T, dag map[string][]string) {
	t.Helper()
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(dag))
	var visit func(pkg string, stack []string)
	visit = func(pkg string, stack []string) {
		switch state[pkg] {
		case visiting:
			t.Fatalf("cycle in allowedInternalDAG: %s -> %s", strings.Join(stack, " -> "), pkg)
		case visited:
			return
		}
		state[pkg] = visiting
		nextStack := append(stack, pkg)
		for _, dep := range dag[pkg] {
			if _, exists := dag[dep]; !exists {
				t.Fatalf("allowedInternalDAG[%q] references unknown package %q", pkg, dep)
			}
			visit(dep, nextStack)
		}
		state[pkg] = visited
	}
	for pkg := range dag {
		visit(pkg, nil)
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
