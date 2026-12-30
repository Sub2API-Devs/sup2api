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
	guardModule      = "github.com/Sub2API-Devs/sup2api/next/plugins/antigravity"
	guardEntry       = "antigravity" // the one internal package main may import
	guardFileLines   = 380           // exclusive
	guardFields      = 32
	guardNestingMost = 3
)

var (
	// guardPackages are the internal packages and what each may import of
	// the others.
	guardPackages = map[string][]string{
		"hubcfg":      {},
		"account":     {"hubcfg"},
		"antigravity": {"hubcfg", "account"},
	}
	// guardDeps are the modules go.mod may require directly, and the only
	// ones production code imports beside the standard library.
	guardDeps = []string{
		"github.com/Sub2API-Devs/sup2api/next/sdk",
		"github.com/Sub2API-Devs/sup2api/next/subhub-client",
		"github.com/tidwall/gjson",
		"google.golang.org/grpc",
		"google.golang.org/protobuf",
	}
	// The plugin starts no process and opens no connection of its own: the
	// core sends its requests.
	guardForbidden = []string{"os/exec", "crypto/tls", "net"}
)

func TestArchitectureGuard(t *testing.T) {
	entries, err := os.ReadDir("internal")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if _, ok := guardPackages[e.Name()]; !ok || !e.IsDir() {
			t.Errorf("unexpected internal/%s", e.Name())
		}
	}
	if len(entries) != len(guardPackages) {
		t.Errorf("internal/ has %d packages, want %d", len(entries), len(guardPackages))
	}
	if cycle := guardCycle(guardPackages); cycle != "" {
		t.Errorf("the allowed imports have a cycle at %s", cycle)
	}
	checked := 0
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && guardSkips(path, d.Name()):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		checked++
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, p := range guardProblems(t, filepath.ToSlash(path), src) {
			t.Error(p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("no production file checked")
	}
}

// guardSkips reports whether dir has no production code of this module: what is
// built elsewhere, hidden directories, and other modules with guards of their own.
func guardSkips(dir, name string) bool {
	if dir == "." {
		return false
	}
	if strings.HasPrefix(name, ".") || slices.Contains([]string{"node_modules", "ui", "assets", "i18n", "runtimes"}, name) {
		return true
	}
	return isNestedModule(dir)
}

// isNestedModule reports whether dir is another Go module below this one.
func isNestedModule(dir string) bool {
	if dir == "." {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil
}

// The guard itself must see what it is there for.
func TestArchitectureGuardFindsProblems(t *testing.T) {
	const inner = "internal/" + guardEntry + "/x.go"
	for name, tc := range map[string]struct{ path, src string }{
		"exec":           {inner, `import _ "os/exec"`},
		"tls":            {inner, `import _ "crypto/tls"`},
		"net":            {inner, `import _ "net"`},
		"gin":            {inner, `import _ "github.com/gin-gonic/gin"`},
		"utls":           {inner, `import _ "github.com/refraction-networking/utls"`},
		"module prefix":  {inner, `import _ "google.golang.org/grpcx"`},
		"unknown":        {inner, `import _ "` + guardModule + `/internal/other"`},
		"nested package": {inner, `import _ "` + guardModule + `/internal/` + guardEntry + `/sub"`},
		"outside":        {inner, `import _ "` + guardModule + `/pkg"`},
		"main":           {"main.go", `import _ "` + guardModule + `/internal/other"`},
		"upwards":        {"internal/other/x.go", `import _ "` + guardModule + `/internal/` + guardEntry + `"`},
		"private domain": {inner, `const a = "x.CliCodePlus.example"`},
		"dag":            {"internal/account/x.go", `import _ "` + guardModule + `/internal/` + guardEntry + `"`},
		"nesting":        {inner, `func f() { for { if true { switch { default: if true { } } } } }`},
		"label":          {inner, `func f() { a: for { for { for { if true { break a } } } } }`},
		"closure":        {inner, `var f = func() { for { if true { for { if true { } } } } }`},
		"else":           {inner, `func f() { for { for { if true { } else { if true { } } } } }`},
		"struct":         {inner, "type s struct {\n" + strings.Repeat("_ int\n", guardFields+1) + "}"},
		"struct line":    {inner, "type s struct { " + strings.Repeat("_, ", guardFields) + "_ int }"},
		"lines":          {inner, strings.Repeat("\n", guardFileLines)},
	} {
		if len(guardProblems(t, tc.path, []byte("package p\n"+tc.src+"\n"))) == 0 {
			t.Errorf("%s: not found", name)
		}
	}
	if p := guardProblems(t, inner, []byte("package p\nimport _ \"google.golang.org/grpc/codes\"\nfunc f() { a: for { for { if true { break a } else if false { } } } }\n")); len(p) != 0 {
		t.Errorf("found in good code: %q", p)
	}
	if guardCycle(map[string][]string{"a": {"b"}, "b": {"a"}}) == "" || guardCycle(map[string][]string{"a": {"b"}}) == "" {
		t.Error("a cycle or an unknown package of the allowed imports was not found")
	}
	if got := guardUnexpectedDeps("module m\n\nrequire github.com/a/b v1.0.0\n\nrequire (\n\tgithub.com/c/d v1.0.0\n\tgithub.com/e/f v1.0.0 // indirect\n)\n"); !slices.Equal(got, []string{"github.com/a/b", "github.com/c/d"}) {
		t.Errorf("unexpected requirements = %q", got)
	}
}

func TestDirectDependencies(t *testing.T) {
	raw, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range guardUnexpectedDeps(string(raw)) {
		t.Errorf("go.mod requires %s directly, allowed are %v", m, guardDeps)
	}
	if !strings.Contains(string(raw), guardDeps[0]+" v") {
		t.Error("the requirements of go.mod were not found")
	}
}

// guardUnexpectedDeps are the modules a go.mod requires directly and may not.
func guardUnexpectedDeps(mod string) []string {
	var out []string
	for line := range strings.Lines(mod) {
		f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "require "))
		direct := len(f) == 2 && strings.Contains(f[0], ".") && strings.HasPrefix(f[1], "v")
		if direct && !slices.Contains(guardDeps, f[0]) {
			out = append(out, f[0])
		}
	}
	return out
}

// guardCycle is a package that imports itself through others or that is not
// listed, "" when there is none.
func guardCycle(dag map[string][]string) string {
	var visit func(pkg string, path []string) string
	visit = func(pkg string, path []string) string {
		deps, ok := dag[pkg]
		if !ok || slices.Contains(path, pkg) {
			return pkg
		}
		for _, dep := range deps {
			if bad := visit(dep, append(slices.Clone(path), pkg)); bad != "" {
				return bad
			}
		}
		return ""
	}
	for pkg := range dag {
		if bad := visit(pkg, nil); bad != "" {
			return bad
		}
	}
	return ""
}

func guardProblems(t *testing.T, path string, src []byte) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	report := func(n ast.Node, what string) {
		out = append(out, fset.Position(n.Pos()).String()+": "+what)
	}
	if lines := bytes.Count(src, []byte("\n")); lines >= guardFileLines {
		report(file, "has "+strconv.Itoa(lines)+" lines")
	}
	if bytes.Contains(bytes.ToLower(src), []byte("clicodeplus")) {
		report(file, "names a private domain")
	}
	owner := ""
	if rest, ok := strings.CutPrefix(path, "internal/"); ok {
		owner, _, _ = strings.Cut(rest, "/")
	}
	for _, imp := range file.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); !guardImportAllowed(owner, p) {
			report(imp, "may not import "+p)
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.StructType:
			if n := x.Fields.NumFields(); n > guardFields {
				report(x, "struct has "+strconv.Itoa(n)+" fields")
			}
		case *ast.FuncDecl:
			if x.Body != nil && guardNesting(x.Body) > guardNestingMost {
				report(x, "func "+x.Name.Name+" is nested too deep")
			}
		case *ast.FuncLit:
			if guardNesting(x.Body) > guardNestingMost {
				report(x, "closure is nested too deep")
			}
		}
		return true
	})
	return out
}

// guardImportAllowed reports whether the internal package owner, "" for main,
// may import path.
func guardImportAllowed(owner, path string) bool {
	if strings.HasPrefix(path, guardModule+"/") {
		pkg, ok := strings.CutPrefix(path, guardModule+"/internal/")
		if owner == "" {
			return ok && pkg == guardEntry
		}
		return ok && slices.Contains(guardPackages[owner], pkg)
	}
	if first, _, _ := strings.Cut(path, "/"); !strings.Contains(first, ".") {
		return !slices.Contains(guardForbidden, path)
	}
	return slices.ContainsFunc(guardDeps, func(m string) bool { return path == m || strings.HasPrefix(path, m+"/") })
}

// guardNesting is how many control blocks and closures are inside one another
// below root, also behind labels. An else-if is as deep as its if.
func guardNesting(root ast.Node) int {
	deepest := 0
	var walk func(n ast.Node, depth int)
	walk = func(root ast.Node, depth int) {
		deepest = max(deepest, depth)
		ast.Inspect(root, func(n ast.Node) bool {
			if n == nil || n == root {
				return true
			}
			switch x := n.(type) {
			case *ast.IfStmt:
				if outer, ok := root.(*ast.IfStmt); ok && outer.Else == x {
					walk(x, depth)
					return false
				}
				walk(x, depth+1)
				return false
			case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.FuncLit:
				walk(n, depth+1)
				return false
			}
			return true
		})
	}
	walk(root, 0)
	return deepest
}
