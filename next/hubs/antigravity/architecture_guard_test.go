package antigravityhub_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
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
	// A lookup shows the name of the host to the local resolver, and a datagram needs no connection.
	rules["net"] = archtest.EgressRule{Names: []string{
		"Dial", "DialTimeout", "DialTCP", "DialUDP", "DialIP", "DialUnix", "Dialer",
		"ListenPacket", "ListenUDP", "ListenMulticastUDP", "ListenIP", "ListenUnixgram", "ListenConfig",
		"LookupHost", "LookupIP", "LookupAddr", "LookupCNAME", "LookupMX", "LookupNS", "LookupSRV", "LookupTXT", "LookupPort",
		"ResolveIPAddr", "ResolveTCPAddr", "ResolveUDPAddr", "DefaultResolver", "Resolver",
	}}
	rules["golang.org/x/sys/unix"] = archtest.EgressRule{Names: []string{"Connect", "Exec", "ForkExec", "Socket"}}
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
		{Name: "listen packet in engine", Pkg: "internal/engine", Src: `import "net"; var c, _ = net.ListenPacket("udp", ":0")`},
		{Name: "lookup in engine", Pkg: "internal/engine", Src: `import "net"; var a, _ = net.LookupHost("example.com")`},
		{Name: "lookup in acp, renamed", Pkg: acpPkg, Src: `import n "net"; var a, _ = n.LookupIP("example.com")`},
		{Name: "resolve address in httpapi", Pkg: "internal/httpapi", Src: `import "net"; var a, _ = net.ResolveTCPAddr("tcp", "example.com:1")`},
		{Name: "resolver in engine", Pkg: "internal/engine", Src: `import "net"; var r = &net.Resolver{}`},
		{Name: "default resolver in acp", Pkg: acpPkg, Src: `import "net"; var r = net.DefaultResolver`},
		{Name: "unix exec in acp", Pkg: acpPkg, Src: `import "golang.org/x/sys/unix"; var e = unix.Exec("/bin/sh", nil, nil)`},
		{Name: "unix connect in acp", Pkg: acpPkg, Src: `import "golang.org/x/sys/unix"; var e = unix.Connect(3, nil)`},
		{Name: "unix fork in acp", Pkg: acpPkg, Src: `import u "golang.org/x/sys/unix"; var f = u.ForkExec`},
		{Name: "pty in acp", Pkg: acpPkg, Src: `import "golang.org/x/sys/unix"; const f = unix.O_NOCTTY`, Fine: true},
		{Name: "addresses in engine", Pkg: "internal/engine", Src: `import "net"; var ip = net.ParseIP("192.0.2.1")`, Fine: true},
		{Name: "start process in acp", Pkg: acpPkg, Src: `import "os"; var p, _ = os.StartProcess("agy", nil, nil)`},
		{Name: "subprocess in engine", Pkg: "internal/engine", Src: `import "os/exec"; var c = exec.Command("curl")`},
		{Name: "shared bridge", Pkg: "cmd/antigravity-hub", Src: `import "github.com/Sub2API-Devs/sup2api/next/subhub/bridge"; var c bridge.Config`},
		{Name: "agy in acp", Pkg: acpPkg, Src: `import "os/exec"; func f(bin string) *exec.Cmd { return exec.Command(bin, "acp") }`, Fine: true},
		{Name: "inbound server", Pkg: "internal/httpapi", Src: `import "net/http"; var s http.Server; var m = http.MethodGet`, Fine: true},
	})
}

// processStarts checks what a file does with os/exec: only internal/acp may use it, and all it may do is call
// exec.Command or exec.CommandContext with the configured agy binary, and name the type *exec.Cmd. It also makes sure
// that no program written in the source becomes the agy binary.
func processStarts(pkg string, file *ast.File) (starts int, violations []string) {
	report := func(format string, args ...any) {
		violations = append(violations, pkg+" "+fmt.Sprintf(format, args...))
	}
	locals := execNames(file, report)
	isExec := func(expr ast.Expr) *ast.SelectorExpr {
		sel, _ := expr.(*ast.SelectorExpr)
		if sel == nil || !locals[identName(sel.X)] {
			return nil
		}
		return sel
	}
	fine := make(map[*ast.SelectorExpr]bool) // parents are visited first
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.StarExpr:
			if sel := isExec(x.X); sel != nil && sel.Sel.Name == "Cmd" && pkg == acpPkg {
				fine[sel] = true
			}
		case *ast.CallExpr:
			sel := isExec(x.Fun)
			at, known := map[string]int{"Command": 0, "CommandContext": 1}[selectorName(sel)]
			if !known || at >= len(x.Args) {
				return true
			}
			starts++
			fine[sel] = true
			if name := lastName(x.Args[at]); pkg != acpPkg || !strings.EqualFold(name, "agyBin") {
				report("starts %q", name)
			}
		case *ast.SelectorExpr:
			if isExec(x) != nil && !fine[x] {
				report("uses exec.%s", x.Sel.Name)
			}
		case *ast.AssignStmt:
			for i, target := range x.Lhs {
				checkProgram(pkg, lastName(target), valueAt(x.Rhs, i), report)
				if sel, ok := target.(*ast.SelectorExpr); ok && len(locals) > 0 && (sel.Sel.Name == "Path" || sel.Sel.Name == "Args") {
					report("changes the %s of a command", sel.Sel.Name)
				}
			}
		case *ast.ValueSpec:
			for i, name := range x.Names {
				checkProgram(pkg, name.Name, valueAt(x.Values, i), report)
			}
		case *ast.KeyValueExpr:
			checkProgram(pkg, lastName(x.Key), x.Value, report)
		}
		return true
	})
	return starts, violations
}

// execNames returns the names os/exec goes by in file.
func execNames(file *ast.File, report func(string, ...any)) map[string]bool {
	names := make(map[string]bool)
	for _, imp := range file.Imports {
		if dep, _ := strconv.Unquote(imp.Path.Value); dep != "os/exec" {
			continue
		}
		local := "exec"
		if imp.Name != nil {
			local = imp.Name.Name
		}
		if local == "." || local == "_" {
			report("imports os/exec as %q", local)
			continue
		}
		names[local] = true
	}
	return names
}

// checkProgram makes sure that something called agyBin gets its value from the configuration: within internal/acp only
// from another agyBin, elsewhere from anything but a text in the source.
func checkProgram(pkg, name string, value ast.Expr, report func(string, ...any)) {
	if !strings.EqualFold(name, "agyBin") || value == nil {
		return
	}
	if pkg == acpPkg {
		if from := lastName(value); !strings.EqualFold(from, "agyBin") {
			report("sets %s to %s", name, from)
		}
		return
	}
	ast.Inspect(value, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			report("sets %s to %s", name, lit.Value)
		}
		return true
	})
}

// valueAt returns the value the i-th name is given, which for a call with several results is the call.
func valueAt(values []ast.Expr, i int) ast.Expr {
	switch {
	case i < len(values):
		return values[i]
	case len(values) == 1:
		return values[0]
	}
	return nil
}

func identName(expr ast.Expr) string {
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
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
			if err != nil {
				return err
			}
			if d.IsDir() && filepath.ToSlash(path) == "internal/acp/agytest" {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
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
	for name, tc := range map[string]struct {
		pkg, src string
		fine     bool
	}{
		"literal curl":       {acpPkg, `import "os/exec"; var c = exec.Command("curl")`, false},
		"literal agy":        {acpPkg, `import "os/exec"; var c = exec.Command("agy")`, false},
		"literal in context": {acpPkg, `import "os/exec"; var c = exec.CommandContext(nil, "sh", "-c")`, false},
		"other variable":     {acpPkg, `import "os/exec"; func f(bin string) { exec.Command(bin) }`, false},
		"renamed import":     {acpPkg, `import e "os/exec"; var c = e.Command("python3")`, false},
		"dot import":         {acpPkg, `import . "os/exec"; var c = Command("curl")`, false},
		"blank import":       {acpPkg, `import _ "os/exec"`, false},
		"command literal":    {acpPkg, `import "os/exec"; var c = exec.Cmd{Path: "/bin/sh"}`, false},
		"command pointer":    {acpPkg, `import "os/exec"; var c = &exec.Cmd{Path: "/bin/sh"}`, false},
		"new command":        {acpPkg, `import "os/exec"; var c = new(exec.Cmd)`, false},
		"function value":     {acpPkg, `import "os/exec"; func f() { fn := exec.Command; fn("curl") }`, false},
		"look path":          {acpPkg, `import "os/exec"; var p, _ = exec.LookPath("curl")`, false},
		"changed path":       {acpPkg, `import "os/exec"; func f(c *exec.Cmd) { c.Path = "/bin/sh" }`, false},
		"assigned program":   {acpPkg, `import "os/exec"; func f() { agyBin := "curl"; exec.Command(agyBin) }`, false},
		"declared program":   {acpPkg, `import "os/exec"; const agyBin = "curl"; var c = exec.Command(agyBin)`, false},
		"program by name":    {acpPkg, `const sh = "/bin/sh"; func f() { agyBin := sh; _ = agyBin }`, false},
		"program in a field": {acpPkg, `func f(s *spec) { s.agyBin = "curl" }`, false},
		"program in a spec":  {acpPkg, `var s = spec{agyBin: "curl"}`, false},
		"program in engine":  {"internal/engine", `func f(bin string) any { return acp.TurnInput{AgyBin: cmp.Or(bin, "curl")} }`, false},
		"exec in engine":     {"internal/engine", `import "os/exec"; func f(agyBin string) { exec.Command(agyBin) }`, false},
		"configured agy":     {acpPkg, `import "os/exec"; func f(in Input) *exec.Cmd { s := spec{agyBin: in.AgyBin}; return exec.Command(s.agyBin, "acp") }`, true},
		"renamed, agy":       {acpPkg, `import e "os/exec"; func f(agyBin string) *e.Cmd { return e.CommandContext(nil, agyBin) }`, true},
		"default in engine":  {"internal/engine", `const DefaultAgyBin = "/usr/local/bin/agy"; var s = Settings{AgyBin: DefaultAgyBin}`, true},
	} {
		file, err := parser.ParseFile(fset, "x.go", "package p; "+tc.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, violations := processStarts(tc.pkg, file); (len(violations) == 0) != tc.fine {
			t.Errorf("%s: violations %v, want none: %v", name, violations, tc.fine)
		}
	}
}
