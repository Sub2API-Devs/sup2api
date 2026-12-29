package codexhub_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	moduleImportPrefix  = "github.com/Sub2API-Devs/sup2api/next/hubs/codex/"
	sharedImportPrefix  = "github.com/Sub2API-Devs/sup2api/next/subhub/"
	maxProdFileLines    = 380
	maxStructFields     = 32
	maxFuncBlockNesting = 3
)

// allowedInternalDeps is the layer allowlist of the packages outside internal/engine/**, which checkLayerBoundary
// handles. The whole graph must also be acyclic.
var allowedInternalDeps = map[string][]string{
	"internal/identity":   {},
	"internal/migrations": {},
	"internal/webui":      {},
	"internal/config":     {"internal/identity"},
	"internal/clibin":     {"internal/identity"},
	"internal/bridge":     {"internal/clibin", "internal/identity"},
	"internal/store":      {"internal/identity", "internal/migrations"},
	"internal/httpapi":    {"internal/engine", "internal/identity", "internal/store", "internal/webui"},
	// Test support: only _test.go files may import it (TestOutboundNetworkOnlyThroughTheBridge).
	"internal/bridge/bridgetest":         {},
	"internal/bridge/bridgetest/fakecli": {"internal/bridge/bridgetest", "internal/identity"},
	"cmd/codex-hub": {
		"internal/bridge",
		"internal/config",
		"internal/engine",
		"internal/httpapi",
		"internal/identity",
		"internal/store",
	},
}

// allowedSharedDeps does the same for the shared core (next/subhub): persistence, sessions and the outbound bridge
// stay with the packages that own them. Packages not listed here may import none of it.
var allowedSharedDeps = map[string][]string{
	"internal/identity":                  {"hubcore"},
	"internal/webui":                     {"webui"},
	"internal/config":                    {"config"},
	"internal/clibin":                    {"clibin"},
	"internal/bridge":                    {"bridge"},
	"internal/bridge/bridgetest":         {"bridge", "bridge/bridgetest"},
	"internal/bridge/bridgetest/fakecli": {"bridge/bridgetest"},
	"internal/store":                     {"crypto", "store"},
	"internal/engine":                    {"bridge", "hubcore"},
	"internal/engine/account":            {"hubcore"},
	"internal/engine/simstate":           {"kvstore"},
	"internal/engine/bgtelemetry":        {"kvstore"},
	"internal/httpapi":                   {"authz", "bridge", "config", "crypto", "httpapi", "hubcore", "valkey"},
	"cmd/codex-hub":                      {"authz", "bridge", "config", "crypto", "httpapi", "hubcore", "valkey"},
}

func TestArchitectureQualityGatesAndDAG(t *testing.T) {
	fset := token.NewFileSet()
	checkedProdFiles := 0
	importGraph := make(map[string]map[string]bool)

	err := filepath.WalkDir(".", func(filePath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "web", "dist", "vendor":
				return filepath.SkipDir
			}
			if strings.HasPrefix(d.Name(), ".") && d.Name() != "." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(filePath, ".go") {
			return nil
		}

		rel := filepath.ToSlash(filePath)
		pkgRel := path.Dir(rel)
		isTestFile := strings.HasSuffix(rel, "_test.go")

		src, err := os.ReadFile(filePath)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		af, err := parser.ParseFile(fset, filePath, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}

		checkFileImports(t, rel, pkgRel, isTestFile, af.Imports, importGraph)
		if isTestFile {
			return nil
		}

		checkedProdFiles++
		if lines := countFileLines(src); lines > maxProdFileLines {
			t.Errorf("%s has %d lines (must be <= %d)", rel, lines, maxProdFileLines)
		}
		inspectProdAST(t, fset, rel, af)
		return nil
	})
	if err != nil {
		t.Fatalf("walk codex-hub: %v", err)
	}
	if checkedProdFiles == 0 {
		t.Fatal("architecture guard inspected 0 production .go files")
	}

	verifyAcyclicGraph(t, importGraph)
}

func checkFileImports(
	t *testing.T,
	relFile, pkgRel string,
	isTestFile bool,
	imports []*ast.ImportSpec,
	graph map[string]map[string]bool,
) {
	isEnginePkg := pkgRel == "internal/engine" || strings.HasPrefix(pkgRel, "internal/engine/")
	for _, imp := range imports {
		rawPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if shared, ok := strings.CutPrefix(rawPath, sharedImportPrefix); ok && !isTestFile {
			if !slices.Contains(allowedSharedDeps[pkgRel], shared) {
				t.Errorf("%s (%s) imports subhub/%s, allowed are %v", relFile, pkgRel, shared, allowedSharedDeps[pkgRel])
			}
		}
		if !strings.HasPrefix(rawPath, moduleImportPrefix) {
			continue
		}
		depRel := strings.TrimPrefix(rawPath, moduleImportPrefix)

		// Strict facade boundary: nothing outside internal/engine/** (including _test.go!)
		// may import internal/engine/* subpackages directly.
		if !isEnginePkg && strings.HasPrefix(depRel, "internal/engine/") {
			t.Errorf("%s (%s) imports engine subpackage %q directly; use internal/engine facade", relFile, pkgRel, depRel)
		}
		if isTestFile || depRel == pkgRel {
			continue
		}

		if graph[pkgRel] == nil {
			graph[pkgRel] = make(map[string]bool)
		}
		graph[pkgRel][depRel] = true

		checkLayerBoundary(t, relFile, pkgRel, depRel)
	}
}

func checkLayerBoundary(t *testing.T, relFile, pkgRel, depRel string) {
	if pkgRel == "internal/engine" {
		if depRel != "internal/bridge" && depRel != "internal/identity" && !strings.HasPrefix(depRel, "internal/engine/") {
			t.Errorf("%s (internal/engine) imports forbidden package %q", relFile, depRel)
		}
		return
	}
	if strings.HasPrefix(pkgRel, "internal/engine/") {
		if !strings.HasPrefix(depRel, "internal/engine/") {
			t.Errorf("%s (%s) imports forbidden outer package %q", relFile, pkgRel, depRel)
		}
		return
	}
	allowed, known := allowedInternalDeps[pkgRel]
	if !known {
		t.Errorf("%s belongs to unregistered internal package %q (register in architecture_guard_test.go)", relFile, pkgRel)
		return
	}
	if !slices.Contains(allowed, depRel) {
		t.Errorf("%s (%s) imports %q, violating package layer allowlist %v", relFile, pkgRel, depRel, allowed)
	}
}

func verifyAcyclicGraph(t *testing.T, graph map[string]map[string]bool) {
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(graph))
	var stack []string

	var dfs func(pkg string)
	dfs = func(pkg string) {
		state[pkg] = visiting
		stack = append(stack, pkg)
		for dep := range graph[pkg] {
			switch state[dep] {
			case visiting:
				idx := slices.Index(stack, dep)
				cycle := append(slices.Clone(stack[max(idx, 0):]), dep)
				t.Errorf("internal package import cycle detected: %s", strings.Join(cycle, " -> "))
			case unvisited:
				dfs(dep)
			}
		}
		stack = stack[:len(stack)-1]
		state[pkg] = visited
	}

	for pkg := range graph {
		if state[pkg] == unvisited {
			dfs(pkg)
		}
	}
}

func countFileLines(src []byte) int {
	trimmed := bytes.TrimRight(src, "\r\n")
	if len(trimmed) == 0 {
		return 0
	}
	return bytes.Count(trimmed, []byte{'\n'}) + 1
}

func countStructFields(st *ast.StructType) int {
	if st == nil || st.Fields == nil {
		return 0
	}
	total := 0
	for _, f := range st.Fields.List {
		total += max(len(f.Names), 1)
	}
	return total
}

func inspectProdAST(t *testing.T, fset *token.FileSet, rel string, af *ast.File) {
	namedStructs := make(map[*ast.StructType]string)
	ast.Inspect(af, func(n ast.Node) bool {
		if ts, ok := n.(*ast.TypeSpec); ok {
			if st, isSt := ts.Type.(*ast.StructType); isSt {
				namedStructs[st] = ts.Name.Name
			}
		}
		return true
	})

	ast.Inspect(af, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.StructType:
			if fields := countStructFields(x); fields > maxStructFields {
				pos := fset.Position(x.Pos())
				name := namedStructs[x]
				if name == "" {
					name = "<anonymous>"
				}
				t.Errorf("%s:%d: struct %s has %d fields (must be <= %d)", rel, pos.Line, name, fields, maxStructFields)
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
	case *ast.CaseClause:
		for _, e := range s.List {
			checkExprs(cur, e)
		}
		checkList(s.Body, cur)
	case *ast.CommClause:
		checkExprs(cur, s.Comm)
		checkList(s.Body, cur)
	default:
		checkExprs(cur, s)
	}
	return best
}
