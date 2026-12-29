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
}{
	"crypto/tls": {allowed: []string{"internal/store", "internal/valkey"}},
	"net/http": {
		names:   []string{"Client", "Transport", "DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"},
		allowed: []string{"internal/bridge"},
	},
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
	} {
		af, err := parser.ParseFile(token.NewFileSet(), tc.name, "package p; "+tc.src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(egressViolations(tc.pkg, af)) == 0 {
			t.Errorf("%s in %s was not detected", tc.name, tc.pkg)
		}
	}
	af, err := parser.ParseFile(token.NewFileSet(), "ok", `package p; import "net/http"; var s http.Server; var m = http.MethodGet`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := egressViolations("cmd/codex-hub", af); len(got) != 0 {
		t.Errorf("an inbound server was rejected: %v", got)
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
