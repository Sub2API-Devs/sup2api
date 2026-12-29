package subhubclient

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const (
	guardMaxFileLines    = 380 // exclusive
	guardMaxStructFields = 32
	guardMaxNesting      = 3
)

var (
	// Everything else is the standard library or a dependency of the SDK
	// that the thin plugins must not get through this module.
	guardAllowedImports = []string{
		"github.com/Sub2API-Devs/sup2api/next/sdk/",
		"google.golang.org/grpc/",
		"google.golang.org/protobuf/",
	}
	guardForbiddenImports = map[string]bool{"os/exec": true, "crypto/tls": true}
	guardPlatformWords    = regexp.MustCompile(`(?i)codex|cxh_|gpt_accounts|chatgpt|openai|grok|gemini|antigravity`)
	guardVerdictHeader    = regexp.MustCompile(`(?i)^x-.*verdict`)
)

func TestArchitectureGuard(t *testing.T) {
	checked := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		checked++
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, p := range guardProblems(t, path, src) {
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

// The guard itself must see what it is there for.
func TestArchitectureGuardFindsProblems(t *testing.T) {
	for name, src := range map[string]string{
		"exec":          `import _ "os/exec"`,
		"tls":           `import _ "crypto/tls"`,
		"gin":           `import _ "github.com/gin-gonic/gin"`,
		"gorm":          `import _ "gorm.io/gorm"`,
		"redis":         `import _ "github.com/redis/go-redis/v9"`,
		"pgx":           `import _ "github.com/jackc/pgx/v5"`,
		"casbin":        `import _ "github.com/casbin/casbin/v2"`,
		"platform":      `const a = "codex"`,
		"openai":        `const a = "OpenAI"`,
		"grok":          `const a = "Grok"`,
		"gemini":        `const a = "gemini"`,
		"antigravity":   `// Antigravity`,
		"key prefix":    `const a = "cxh_ak_"`,
		"header prefix": `const a = "X-Codex-Hub-"`,
		"verdict":       `const a = "X-SubHub-Verdict"`,
		"nesting":       `func f() { for { if true { switch { default: if true { } } } } }`,
		"label":         `func f() { a: for { for { for { break a } } } }`,
		"closure":       `func f() { _ = func() { for { if true { for { if true { } } } } } }`,
		"struct":        "type s struct {\n" + strings.Repeat("_ int\n", guardMaxStructFields+1) + "}",
		"lines":         strings.Repeat("\n", guardMaxFileLines),
	} {
		if len(guardProblems(t, name+".go", []byte("package p\n"+src+"\n"))) == 0 {
			t.Errorf("%s: not found", name)
		}
	}
}

// go.mod: the SDK, what its generated code needs, and nothing else directly.
func TestGoModRequiresOnlyTheSDK(t *testing.T) {
	raw, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(raw)) {
		fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "require "))
		if len(fields) != 2 || !strings.Contains(fields[0], ".") || !strings.HasPrefix(fields[1], "v") {
			continue // not a requirement, or an indirect one
		}
		switch fields[0] {
		case "github.com/Sub2API-Devs/sup2api/next/sdk", "google.golang.org/grpc", "google.golang.org/protobuf":
		default:
			t.Errorf("go.mod requires %s directly", fields[0])
		}
	}
}

func guardProblems(t *testing.T, path string, src []byte) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	report := func(n ast.Node, what string) {
		out = append(out, fset.Position(n.Pos()).String()+": "+what)
	}
	if lines := bytes.Count(src, []byte("\n")); lines >= guardMaxFileLines {
		report(file, "has "+strconv.Itoa(lines)+" lines")
	}
	if w := guardPlatformWords.Find(src); w != nil {
		report(file, "names a platform: "+string(w))
	}
	for _, imp := range file.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if guardForbiddenImports[p] || strings.Contains(strings.Split(p, "/")[0], ".") && !guardAllowed(p) {
			report(imp, "imports "+p)
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			if s, err := strconv.Unquote(x.Value); err == nil && x.Kind == token.STRING && guardVerdictHeader.MatchString(s) {
				report(x, "verdict header "+s)
			}
		case *ast.StructType:
			if n := x.Fields.NumFields(); n > guardMaxStructFields {
				report(x, "struct has "+strconv.Itoa(n)+" fields")
			}
		case *ast.FuncDecl:
			if x.Body != nil && guardNesting(x.Body) > guardMaxNesting {
				report(x, "func "+x.Name.Name+" is nested too deep")
			}
		case *ast.FuncLit:
			if guardNesting(x.Body) > guardMaxNesting {
				report(x, "closure is nested too deep")
			}
		}
		return true
	})
	return out
}

func guardAllowed(path string) bool {
	for _, p := range guardAllowedImports {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// guardNesting is how many control blocks and closures are inside one another
// below root. An else-if is as deep as its if.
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
			case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.LabeledStmt, *ast.FuncLit:
				walk(n, depth+1)
				return false
			}
			return true
		})
	}
	walk(root, 0)
	return deepest
}
