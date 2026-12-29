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

// egressRules lists the identifiers that open outbound connections, by import path, and the only production
// packages that may use them. Everything sent to OpenAI goes through sub2api-codex-cli, so internal/bridge dials
// just the local bridge endpoint; internal/store and internal/valkey reach PostgreSQL and Valkey.
var egressRules = map[string]struct {
	names   []string // nil forbids the import itself
	allowed []string
	always  []string // forbidden in the allowed packages too
}{
	"crypto/tls": {allowed: []string{"internal/store", "internal/valkey"}},
	"net/http": {
		names:   []string{"Client", "Transport", "DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"},
		allowed: []string{"internal/bridge"},
		// These use the process-wide transport, which honors HTTP_PROXY and dials any host.
		always: []string{"DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"},
	},
	"net/http/httputil": {allowed: []string{"internal/bridge"}},
	"os/exec":           {allowed: []string{"internal/bridge"}},
	"syscall":           {names: []string{"Connect"}, allowed: []string{"internal/bridge"}},
	// Only the in-process lock client; the codes and status subpackages are plain error values.
	"google.golang.org/grpc": {allowed: []string{"internal/engine"}},
	"net": {
		names:   []string{"Dial", "DialTimeout", "DialTCP", "DialUDP", "DialIP", "DialUnix", "Dialer"},
		allowed: []string{"internal/bridge", "internal/store", "internal/valkey"},
	},
	"github.com/coder/websocket":   {names: []string{"Dial"}, allowed: []string{"internal/bridge"}},
	"github.com/gorilla/websocket": {allowed: nil},
	"golang.org/x/net/websocket":   {allowed: nil},
	"golang.org/x/net/proxy":       {allowed: nil},
	"golang.org/x/net/http2":       {allowed: nil},
}

func TestOutboundNetworkOnlyThroughTheBridge(t *testing.T) {
	fset := token.NewFileSet()
	transports := 0
	walkProdFiles(t, fset, func(rel, pkg string, af *ast.File) {
		if isBridgetestPkg(pkg) {
			return
		}
		for _, violation := range egressViolations(pkg, af) {
			t.Errorf("%s: %s", rel, violation)
		}
		if pkg == "internal/bridge" {
			transports += countHTTPTransports(af)
		}
		for _, imp := range af.Imports {
			if dep, _ := strconv.Unquote(imp.Path.Value); isBridgetestPkg(strings.TrimPrefix(dep, moduleImportPrefix)) {
				t.Errorf("%s imports the test stub %s; only _test.go files may", rel, dep)
			}
		}
	})
	if transports != 1 {
		t.Errorf("internal/bridge builds %d http.Transport values, want only the loopback one", transports)
	}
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
		{"bare client in bridge", "internal/bridge", `import "net/http"; var c = &http.Client{Timeout: 1}`},
		{"nil transport in bridge", "internal/bridge", `import "net/http"; var c = http.Client{Transport: nil}`},
		{"new client in bridge", "internal/bridge", `import h "net/http"; var c = new(h.Client)`},
		{"zero client in bridge", "internal/bridge", `import "net/http"; var c http.Client`},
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
		{"bridge client", "internal/bridge", `import "net/http"; var rt http.RoundTripper; var c *http.Client = &http.Client{Transport: rt}`},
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
		if !ok {
			continue
		}
		names, allowed := rule.names, slices.Contains(rule.allowed, pkg)
		if allowed && rule.always == nil {
			continue
		}
		if allowed {
			names = rule.always
		}
		local := path.Base(dep)
		if imp.Name != nil {
			local = imp.Name.Name
		}
		if names == nil || local == "." {
			out = append(out, "must not import "+dep)
			continue
		}
		restricted[local] = names
		if allowed && dep == "net/http" {
			out = append(out, bareClients(local, af)...)
		}
	}
	ast.Inspect(af, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && slices.Contains(restricted[identName(sel.X)], sel.Sel.Name) {
			out = append(out, "must not use "+identName(sel.X)+"."+sel.Sel.Name)
		}
		return true
	})
	return out
}

// bareClients reports every http.Client value without an explicit Transport: such a client falls back to
// http.DefaultTransport. Pointer types are fine.
func bareClients(httpName string, af *ast.File) []string {
	var out []string
	isClient := func(expr ast.Expr) bool {
		sel, ok := expr.(*ast.SelectorExpr)
		return ok && identName(sel.X) == httpName && sel.Sel.Name == "Client"
	}
	fine := make(map[ast.Expr]bool)
	ast.Inspect(af, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.StarExpr:
			fine[n.X] = true
		case *ast.CompositeLit:
			fine[n.Type] = slices.ContainsFunc(n.Elts, setsTransport)
		case *ast.SelectorExpr:
			if isClient(n) && !fine[n] {
				out = append(out, "must not build an http.Client without a Transport")
			}
		}
		return true
	})
	return out
}

func setsTransport(elt ast.Expr) bool {
	kv, ok := elt.(*ast.KeyValueExpr)
	return ok && identName(kv.Key) == "Transport" && identName(kv.Value) != "nil"
}

func countHTTPTransports(af *ast.File) int {
	n := 0
	ast.Inspect(af, func(node ast.Node) bool {
		if sel, ok := node.(*ast.SelectorExpr); ok && identName(sel.X) == "http" && sel.Sel.Name == "Transport" {
			n++
		}
		return true
	})
	return n
}

func identName(expr ast.Expr) string {
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}
