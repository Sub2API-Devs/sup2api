package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func parse(t *testing.T, path, src string) File {
	t.Helper()
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	dir, _, _ := strings.Cut(path, "/x")
	return File{Path: path, Pkg: dir, Test: strings.HasSuffix(path, "_test.go"), Src: []byte(src), AST: af, fset: fset}
}

func TestBlockNesting(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"flat":                {`x()`, 0},
		"behind a label":      {`outer: for { for { if a { if b { continue outer } } } }`, 4},
		"label inside":        {`if a { inner: for { switch b { case c: if d { break inner } } } }`, 4},
		"else if":             {`if a {} else if b {} else if c {}`, 1},
		"if in else":          {`if a {} else { if b {} }`, 2},
		"closure":             {`f := func() { if a { for range b {} } }; f()`, 3},
		"closure in a return": {`return func() bool { return g(func() { if a {} }) }`, 3},
		"select":              {`select { case <-a: if b {} }`, 2},
		"type switch":         {`switch a.(type) { case int: for {} }`, 2},
		"closure in go":       {`if a { go func() { if b { if c {} } }() }`, 4},
		"closure in a case":   {`switch { case func() bool { if a {}; return b }(): }`, 3},
	} {
		f := parse(t, "p/x.go", "package p\nfunc f() {\n"+tc.body+"\n}")
		got := shapeViolations(f.fset, f.AST)
		depth := blockNesting(f.AST.Decls[0].(*ast.FuncDecl).Body, 0)
		if depth != tc.want || (len(got) > 0) != (tc.want > MaxNesting) {
			t.Errorf("%s: nesting %d, want %d; violations %v", name, depth, tc.want, got)
		}
	}
}

func TestStructFields(t *testing.T) {
	for fields, bad := range map[int]bool{MaxStructFields: false, MaxStructFields + 1: true} {
		f := parse(t, "p/x.go", "package p\ntype T struct {\na, b int\nEmbedded\n"+strings.Repeat("_ int\n", fields-3)+"}")
		if got := shapeViolations(f.fset, f.AST); (len(got) > 0) != bad {
			t.Errorf("%d fields: %v", fields, got)
		}
	}
}

func TestImportRules(t *testing.T) {
	m := Module{
		ImportPrefix: "m/", SharedPrefix: "core/",
		Layers:   map[string][]string{"api": {"engine", "engine/**"}, "engine": {"engine/**"}, "engine/**": {"engine/**"}},
		Shared:   map[string][]string{"api": {"http", "stub"}, "stub": {"stub"}},
		Facades:  []string{"engine"},
		TestOnly: []string{"m/stub", "core/stub"},
	}
	for _, tc := range []struct {
		file, dep string
		bad       bool
	}{
		{"api/x.go", "m/engine", false},
		{"api/x.go", "m/engine/a", true}, // behind the facade
		{"api/x_test.go", "m/engine/a", true},
		{"engine/a/x.go", "m/engine/b", false},
		{"engine/a/x.go", "m/api", true},
		{"other/x.go", "m/engine", true}, // not registered
		{"api/x.go", "core/http", false},
		{"api/x.go", "core/store", true},
		{"engine/x.go", "core/http", true},
		{"api/x.go", "core/stub", true},
		{"api/x_test.go", "core/stub", false},
		{"stub/x.go", "core/stub", false},
		{"api/x.go", "fmt", false},
	} {
		f := parse(t, tc.file, "package p\nimport _ \""+tc.dep+"\"")
		if got := m.importViolations(f); (len(got) > 0) != tc.bad {
			t.Errorf("%s imports %s: %v", tc.file, tc.dep, got)
		}
	}
	if findCycle(map[string][]string{"a": {"b"}, "b": {"c"}, "c": {"b"}}) == nil || findCycle(map[string][]string{"a": {"b", "c"}, "b": {"c"}}) != nil {
		t.Error("import cycles are not recognized")
	}
}
