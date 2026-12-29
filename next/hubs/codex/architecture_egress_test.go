package codexhub_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const bridgetestPkg = "internal/bridge/bridgetest"

// egressRules lists, by import path, the identifiers that open outbound connections or start processes. No production
// package of this module may use them: everything sent to OpenAI goes through sub2api-codex-cli, which subhub/bridge
// starts and dials, and PostgreSQL and Valkey are reached through subhub/store and subhub/valkey.
var egressRules = map[string]struct {
	names   []string // nil forbids the import itself
	allowed []string // packages the rule does not apply to
}{
	"crypto/tls":        {},
	"net/http":          {names: []string{"Client", "Transport", "DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"}},
	"net/http/httputil": {},
	"os/exec":           {},
	"os":                {names: []string{"StartProcess"}},
	"syscall":           {names: []string{"Connect", "ForkExec", "StartProcess", "Exec"}},
	"net":               {names: []string{"Dial", "DialTimeout", "DialTCP", "DialUDP", "DialIP", "DialUnix", "Dialer"}},
	// Only the in-process lock client; the codes and status subpackages are plain error values.
	"google.golang.org/grpc":       {allowed: []string{"internal/engine"}},
	"github.com/coder/websocket":   {names: []string{"Dial"}},
	"github.com/gorilla/websocket": {},
	"golang.org/x/net/websocket":   {},
	"golang.org/x/net/proxy":       {},
	"golang.org/x/net/http2":       {},
}

func TestOutboundNetworkOnlyThroughTheBridge(t *testing.T) {
	fset := token.NewFileSet()
	starts, checked := 0, 0
	walkProdFiles(t, fset, func(rel, pkg string, af *ast.File) {
		checked++
		if isBridgetestPkg(pkg) {
			return
		}
		for _, violation := range egressViolations(pkg, af) {
			t.Errorf("%s: %s", rel, violation)
		}
		for _, imp := range af.Imports {
			dep, _ := strconv.Unquote(imp.Path.Value)
			if isBridgetestPkg(strings.TrimPrefix(dep, moduleImportPrefix)) || strings.HasPrefix(dep, sharedImportPrefix+"bridge/bridgetest") {
				t.Errorf("%s imports the test stub %s; only _test.go files may", rel, dep)
			}
			if dep == sharedImportPrefix+"bridge" {
				starts += checkBridgeStart(t, rel, pkg, af, imp)
			}
		}
	})
	if checked == 0 {
		t.Fatal("egress guard inspected 0 production .go files")
	}
	if starts != 1 {
		t.Errorf("the module starts %d outbound bridges, want the one in internal/bridge", starts)
	}
}

// checkBridgeStart counts the uses of subhub/bridge.Start in af. Only internal/bridge may start the helper: it adds
// the Codex redaction prefixes, environment and compression rule.
func checkBridgeStart(t *testing.T, rel, pkg string, af *ast.File, imp *ast.ImportSpec) int {
	t.Helper()
	local := "bridge"
	if imp.Name != nil {
		local = imp.Name.Name
	}
	starts := 0
	ast.Inspect(af, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && identName(sel.X) == local && sel.Sel.Name == "Start" {
			starts++
		}
		return true
	})
	if starts > 0 && pkg != "internal/bridge" {
		t.Errorf("%s starts its own outbound bridge; use internal/bridge.Start", rel)
	}
	return starts
}

// The guard must catch what it is there for.
func TestEgressGuardDetectsDirectConnections(t *testing.T) {
	for _, tc := range []struct{ name, pkg, src string }{
		{"tls import", "internal/engine", `import "crypto/tls"; var _ tls.Config`},
		{"client literal", "internal/httpapi", `import "net/http"; var c = &http.Client{}`},
		{"aliased transport", "internal/engine/account", `import h "net/http"; var c = new(h.Transport)`},
		{"default client", "cmd/codex-hub", `import "net/http"; var _, _ = http.Get("https://chatgpt.com")`},
		{"dialer", "internal/webui", `import "net"; var d net.Dialer`},
		{"websocket", "internal/httpapi", `import "github.com/coder/websocket"; var d = websocket.Dial`},
		{"dot import", "internal/engine", `import . "net/http"; var c Client`},
		{"tls in bridge", "internal/bridge", `import _ "crypto/tls"`},
		{"subprocess", "internal/engine", `import "os/exec"; var c = exec.Command("curl")`},
		{"reverse proxy", "internal/httpapi", `import "net/http/httputil"; var p httputil.ReverseProxy`},
		{"raw connect", "internal/engine/persona", `import "syscall"; var c = syscall.Connect`},
		{"grpc", "internal/httpapi", `import "google.golang.org/grpc"; var c grpc.ClientConn`},
		{"default client in bridge", "internal/bridge", `import "net/http"; var c = http.DefaultClient`},
		{"http.Get in bridge", "internal/bridge", `import "net/http"; var _, _ = http.Get("https://chatgpt.com")`},
		{"any client in bridge", "internal/bridge", `import "net/http"; var rt http.RoundTripper; var c = &http.Client{Transport: rt}`},
		{"dialer in store", "internal/store", `import "net"; var d net.Dialer`},
		{"tls in store", "internal/store", `import "crypto/tls"; var _ tls.Config`},
		{"websocket in bridge", "internal/bridge", `import "github.com/coder/websocket"; var d = websocket.Dial`},
		{"start process", "internal/engine/clientsim", `import "os"; var p, _ = os.StartProcess("curl", nil, nil)`},
	} {
		af, err := parser.ParseFile(token.NewFileSet(), tc.name, "package p; "+tc.src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(egressViolations(tc.pkg, af)) == 0 {
			t.Errorf("%s in %s was not detected", tc.name, tc.pkg)
		}
	}
	for _, tc := range []struct{ name, pkg, src string }{
		{"inbound server", "cmd/codex-hub", `import "net/http"; var s http.Server; var m = http.MethodGet`},
		{"signal", "cmd/codex-hub", `import "syscall"; var s = syscall.SIGTERM`},
		{"grpc status", "internal/httpapi", `import "google.golang.org/grpc/status"; var e = status.Error`},
		{"grpc lock client", "internal/engine", `import "google.golang.org/grpc"; var c grpc.ClientConnInterface`},
	} {
		af, err := parser.ParseFile(token.NewFileSet(), tc.name, "package p; "+tc.src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := egressViolations(tc.pkg, af); len(got) != 0 {
			t.Errorf("%s in %s was rejected: %v", tc.name, tc.pkg, got)
		}
	}
}

func isBridgetestPkg(pkg string) bool {
	return pkg == bridgetestPkg || strings.HasPrefix(pkg, bridgetestPkg+"/")
}

func walkProdFiles(t *testing.T, fset *token.FileSet, visit func(rel, pkg string, af *ast.File)) {
	t.Helper()
	for _, root := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return err
			}
			af, err := parser.ParseFile(fset, file, nil, 0)
			if err != nil {
				return err
			}
			rel := filepath.ToSlash(file)
			visit(rel, path.Dir(rel), af)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func egressViolations(pkg string, af *ast.File) []string {
	var out []string
	restricted := make(map[string][]string) // local package name -> forbidden identifiers
	for _, imp := range af.Imports {
		dep, _ := strconv.Unquote(imp.Path.Value)
		rule, ok := egressRules[dep]
		if !ok || slices.Contains(rule.allowed, pkg) {
			continue
		}
		local := path.Base(dep)
		if imp.Name != nil {
			local = imp.Name.Name
		}
		if rule.names == nil || local == "." {
			out = append(out, "must not import "+dep)
			continue
		}
		restricted[local] = rule.names
	}
	ast.Inspect(af, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && slices.Contains(restricted[identName(sel.X)], sel.Sel.Name) {
			out = append(out, "must not use "+identName(sel.X)+"."+sel.Sel.Name)
		}
		return true
	})
	return out
}

func identName(expr ast.Expr) string {
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}
