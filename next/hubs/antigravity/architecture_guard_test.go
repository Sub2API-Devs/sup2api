package antigravityhub_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/subhub/archtest"
)

const (
	modulePrefix = "github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/"
	sharedPrefix = "github.com/Sub2API-Devs/sup2api/next/subhub/"
)

var module = archtest.Module{
	ImportPrefix: modulePrefix,
	SharedPrefix: sharedPrefix,
	// The layers of this module.
	Layers: map[string][]string{
		"internal/identity":    {},
		"internal/migrations":  {},
		"internal/webui":       {},
		"internal/config":      {"internal/identity"},
		"internal/store":       {"internal/identity", "internal/migrations"},
		"internal/acp":         {"internal/identity"},
		"internal/acp/agytest": {},
		"internal/engine":      {"internal/acp", "internal/identity"},
		"internal/httpapi":     {"internal/engine", "internal/identity", "internal/store", "internal/webui"},
		"cmd/antigravity-hub": {
			"internal/acp",
			"internal/config",
			"internal/engine",
			"internal/httpapi",
			"internal/identity",
			"internal/store",
		},
	},
	// The same for the shared core: persistence, sessions and outbound connections stay with the packages that own
	// them. Packages not listed here may import none of it.
	Shared: map[string][]string{
		"internal/identity":   {"hubcore"},
		"internal/webui":      {"webui"},
		"internal/config":     {"config"},
		"internal/store":      {"crypto", "store"},
		"internal/acp":        {"hubcore"},
		"internal/engine":     {"hubcore", "valkey"},
		"internal/httpapi":    {"authz", "config", "crypto", "httpapi", "hubcore", "valkey"},
		"cmd/antigravity-hub": {"authz", "hubmain", "valkey"},
	},
	TestOnly: []string{sharedPrefix + "bridge/bridgetest", sharedPrefix + "archtest", modulePrefix + "internal/acp/agytest"},
}

func TestStructure(t *testing.T) { module.CheckStructure(t) }

// acpPkg is the only package that starts processes: the official agy CLI, which is also the only way to the network.
const acpPkg = "internal/acp"

// PostgreSQL and Valkey are reached through subhub/store and subhub/valkey.
func egressRules() archtest.EgressRules {
	rules := archtest.NoEgress().Allow("os/exec", acpPkg)
	// This Hub sends without the shared helper.
	rules[sharedPrefix+"bridge"] = archtest.EgressRule{}
	rules[sharedPrefix+"clibin"] = archtest.EgressRule{}
	return rules
}

func TestOutboundNetworkOnlyThroughAgy(t *testing.T) {
	module.CheckEgress(t, egressRules())
}

func TestEgressGuardDetectsDirectConnections(t *testing.T) {
	archtest.CheckEgressCases(t, egressRules(), []archtest.EgressCase{
		{Name: "tls in engine", Pkg: "internal/engine", Src: `import "crypto/tls"; var _ tls.Config`},
		{Name: "tls in acp", Pkg: acpPkg, Src: `import "crypto/tls"; var _ tls.Config`},
		{Name: "utls in engine", Pkg: "internal/engine", Src: `import utls "github.com/refraction-networking/utls"; var _ utls.Config`},
		{Name: "client in httpapi", Pkg: "internal/httpapi", Src: `import "net/http"; var c = &http.Client{}`},
		{Name: "client in acp", Pkg: acpPkg, Src: `import "net/http"; var c = &http.Client{}`},
		{Name: "transport in engine", Pkg: "internal/engine", Src: `import "net/http"; var c = &http.Transport{}`},
		{Name: "default client in engine", Pkg: "internal/engine", Src: `import "net/http"; var c = http.DefaultClient`},
		{Name: "get in engine", Pkg: "internal/engine", Src: `import "net/http"; var r, _ = http.Get("https://example.com")`},
		{Name: "dot import in engine", Pkg: "internal/engine", Src: `import . "net/http"; var c Client`},
		{Name: "dialer in acp", Pkg: acpPkg, Src: `import "net"; var d net.Dialer`},
		{Name: "start process in acp", Pkg: acpPkg, Src: `import "os"; var p, _ = os.StartProcess("agy", nil, nil)`},
		{Name: "subprocess in engine", Pkg: "internal/engine", Src: `import "os/exec"; var c = exec.Command("curl")`},
		{Name: "shared bridge", Pkg: "cmd/antigravity-hub", Src: `import "github.com/Sub2API-Devs/sup2api/next/subhub/bridge"; var c bridge.Config`},
		{Name: "agy in acp", Pkg: acpPkg, Src: `import "os/exec"; func f(bin string) *exec.Cmd { return exec.Command(bin, "acp") }`, Fine: true},
		{Name: "inbound server", Pkg: "internal/httpapi", Src: `import "net/http"; var s http.Server; var m = http.MethodGet`, Fine: true},
	})
}

// processStarts checks every exec.Command and exec.CommandContext of a file: only internal/acp may start a process, and
// the program must be the configured agy binary, never a name written in the source.
func processStarts(pkg string, file *ast.File) (starts int, violations []string) {
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fun, ok := call.Fun.(*ast.SelectorExpr)
		if ok {
			owner, _ := fun.X.(*ast.Ident)
			ok = owner != nil && owner.Name == "exec"
		}
		program := map[string]int{"Command": 0, "CommandContext": 1}
		if at, known := program[selectorName(fun)]; ok && known && at < len(call.Args) {
			starts++
			if name := lastName(call.Args[at]); pkg != acpPkg || !strings.EqualFold(name, "agyBin") {
				violations = append(violations, fmt.Sprintf("%s starts %q", pkg, name))
			}
		}
		return true
	})
	return starts, violations
}

func selectorName(sel *ast.SelectorExpr) string {
	if sel == nil {
		return ""
	}
	return sel.Sel.Name
}

// lastName returns the name of a variable or field, and the source text of a literal.
func lastName(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.BasicLit:
		return x.Value
	}
	return fmt.Sprintf("%T", expr)
}

func TestOnlyAgyIsStarted(t *testing.T) {
	fset, starts := token.NewFileSet(), 0
	for _, root := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			n, violations := processStarts(filepath.ToSlash(filepath.Dir(path)), file)
			starts += n
			for _, v := range violations {
				t.Errorf("%s: %s", path, v)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if starts < 3 {
		t.Fatalf("found %d process starts, want the worker, the login and the usage command", starts)
	}
	for _, program := range []string{"curl", "wget", "python3", "sh", "bash", "agy"} {
		src := fmt.Sprintf("package acp\nimport \"os/exec\"\nvar c = exec.Command(%q)", program)
		file, err := parser.ParseFile(fset, "x.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, violations := processStarts(acpPkg, file); len(violations) != 1 {
			t.Errorf("a literal %q is not noticed", program)
		}
	}
}
