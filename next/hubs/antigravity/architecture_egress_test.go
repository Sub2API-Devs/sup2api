package antigravityhub_test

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

const (
	transportPkg = "internal/transport" // the only package that dials: uTLS, HTTP/2, account proxies
	acpPkg       = "internal/acp"       // the only package that starts processes: the managed `agy acp` pool
)

// egressRules lists, by import path, the identifiers that open outbound connections or start processes, and the only
// production packages that may use them. PostgreSQL and Valkey are reached through subhub/store and subhub/valkey.
var egressRules = map[string]struct {
	names   []string // nil forbids the import itself
	allowed []string // packages the rule does not apply to
	always  []string // forbidden in the allowed packages too
}{
	"crypto/tls":                            {allowed: []string{transportPkg}},
	"github.com/refraction-networking/utls": {allowed: []string{transportPkg}},
	"net/http": {
		names:   []string{"Client", "Transport", "DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"},
		allowed: []string{transportPkg},
		// These use the process-wide transport: Go's own TLS fingerprint, HTTP_PROXY, no account proxy.
		always: []string{"DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"},
	},
	"net": {
		names:   []string{"Dial", "DialTimeout", "DialTCP", "DialUDP", "DialIP", "DialUnix", "Dialer"},
		allowed: []string{transportPkg},
	},
	"golang.org/x/net/http2": {allowed: []string{transportPkg}},
	"golang.org/x/net/proxy": {allowed: []string{transportPkg}},
	"os/exec":                {allowed: []string{acpPkg}},
	"os":                     {names: []string{"StartProcess"}},
	"syscall":                {names: []string{"Connect", "ForkExec", "StartProcess", "Exec"}},
	// Never needed here; each would bypass the two packages above.
	"net/http/httputil":            {},
	"google.golang.org/grpc":       {},
	"golang.org/x/oauth2":          {},
	"github.com/coder/websocket":   {names: []string{"Dial"}},
	"github.com/gorilla/websocket": {},
	"golang.org/x/net/websocket":   {},
	sharedImportPrefix + "bridge":  {},
	sharedImportPrefix + "clibin":  {},
}

func TestOutboundNetworkOnlyThroughTransportAndACP(t *testing.T) {
	checked := 0
	walkProdFiles(t, token.NewFileSet(), func(rel, pkg string, af *ast.File) {
		checked++
		for _, violation := range egressViolations(pkg, af) {
			t.Errorf("%s: %s", rel, violation)
		}
	})
	if checked == 0 {
		t.Fatal("egress guard inspected 0 production .go files")
	}
}

// The guard must catch what it is there for.
func TestEgressGuardDetectsDirectConnections(t *testing.T) {
	for _, tc := range []struct {
		name, pkg, src string
		bad            bool
	}{
		{"tls in engine", "internal/engine", `import "crypto/tls"; var _ tls.Config`, true},
		{"utls in engine", "internal/engine", `import utls "github.com/refraction-networking/utls"; var _ utls.Config`, true},
		{"client in httpapi", "internal/httpapi", `import "net/http"; var c = &http.Client{}`, true},
		{"dialer in acp", "internal/acp", `import "net"; var d net.Dialer`, true},
		{"subprocess in transport", "internal/transport", `import "os/exec"; var c = exec.Command("curl")`, true},
		{"start process in acp", "internal/acp", `import "os"; var p, _ = os.StartProcess("agy", nil, nil)`, true},
		{"default client in transport", "internal/transport", `import "net/http"; var c = http.DefaultClient`, true},
		{"bare client in transport", "internal/transport", `import "net/http"; var c = &http.Client{Timeout: 1}`, true},
		{"shared bridge", "cmd/antigravity-hub", `import "github.com/Sub2API-Devs/sup2api/next/subhub/bridge"; var c bridge.Config`, true},
		{"dot import in transport", "internal/transport", `import . "net/http"; var c Client`, true},
		{"utls in transport", "internal/transport", `import utls "github.com/refraction-networking/utls"; var _ utls.Config`, false},
		{"dialer in transport", "internal/transport", `import "net"; var d net.Dialer`, false},
		{"explicit client", "internal/transport", `import "net/http"; var rt http.RoundTripper; var c = &http.Client{Transport: rt}`, false},
		{"agy in acp", "internal/acp", `import "os/exec"; var c = exec.Command("agy", "acp")`, false},
		{"inbound server", "internal/httpapi", `import "net/http"; var s http.Server; var m = http.MethodGet`, false},
	} {
		af, err := parser.ParseFile(token.NewFileSet(), tc.name, "package p; "+tc.src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := egressViolations(tc.pkg, af); (len(got) > 0) != tc.bad {
			t.Errorf("%s: violations %v, want some: %v", tc.name, got, tc.bad)
		}
	}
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

func identName(expr ast.Expr) string {
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}
