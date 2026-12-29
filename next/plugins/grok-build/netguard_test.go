package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestNoDirectNetworkTLSOrProcess verifies via Go AST inspection that non-test plugin
// source files never import crypto/tls, websocket libraries, or construct
// direct net/http clients/transports or net dialers/listeners/resolvers.
// The plugin talks to grok-hub through the host alone, and starts no process.
func TestNoDirectNetworkTLSOrProcess(t *testing.T) {
	forbiddenImports := map[string]bool{
		"os/exec": true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/clibridge": true,
		"crypto/tls":                   true,
		"net/http/httptrace":           true,
		"net/http/cookiejar":           true,
		"golang.org/x/net/websocket":   true,
		"golang.org/x/net/proxy":       true,
		"github.com/gorilla/websocket": true,
		"nhooyr.io/websocket":          true,
		"github.com/coder/websocket":   true,
	}
	forbiddenHTTPSelectors := map[string]bool{
		"Client":                true,
		"DefaultClient":         true,
		"Transport":             true,
		"DefaultTransport":      true,
		"NewRequest":            true,
		"NewRequestWithContext": true,
		"Get":                   true,
		"Post":                  true,
		"PostForm":              true,
		"Head":                  true,
		"ListenAndServe":        true,
		"ListenAndServeTLS":     true,
		"Serve":                 true,
		"ServeTLS":              true,
	}
	forbiddenNetPrefixes := []string{
		"Dial",
		"Listen",
		"Lookup",
	}
	forbiddenNetExact := map[string]bool{
		"Resolver":        true,
		"DefaultResolver": true,
	}

	fset := token.NewFileSet()
	scanned := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel := filepath.ToSlash(path)
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "ui", "runtimes":
				return filepath.SkipDir
			}
			if isNestedModule(path) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}

		scanned++
		fileAST, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}

		httpAliases := map[string]bool{}
		netAliases := map[string]bool{}
		for _, imp := range fileAST.Imports {
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if forbiddenImports[impPath] {
				pos := fset.Position(imp.Pos())
				t.Errorf("%s:%d: forbidden import %q (all outbound traffic must traverse HostService)", rel, pos.Line, impPath)
			}
			alias := ""
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			switch impPath {
			case "net/http":
				if alias == "." {
					pos := fset.Position(imp.Pos())
					t.Errorf("%s:%d: dot-import of net/http is forbidden", rel, pos.Line)
				} else if alias != "_" {
					if alias == "" {
						alias = "http"
					}
					httpAliases[alias] = true
				}
			case "net":
				if alias == "." {
					pos := fset.Position(imp.Pos())
					t.Errorf("%s:%d: dot-import of net is forbidden", rel, pos.Line)
				} else if alias != "_" {
					if alias == "" {
						alias = "net"
					}
					netAliases[alias] = true
				}
			}
		}

		ast.Inspect(fileAST, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkgIdent, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			name := sel.Sel.Name
			if httpAliases[pkgIdent.Name] && forbiddenHTTPSelectors[name] {
				pos := fset.Position(sel.Pos())
				t.Errorf("%s:%d: forbidden direct net/http symbol %s.%s", rel, pos.Line, pkgIdent.Name, name)
			}
			if netAliases[pkgIdent.Name] {
				bad := forbiddenNetExact[name]
				for _, pfx := range forbiddenNetPrefixes {
					if strings.HasPrefix(name, pfx) {
						bad = true
						break
					}
				}
				if bad {
					pos := fset.Position(sel.Pos())
					t.Errorf("%s:%d: forbidden direct net symbol %s.%s", rel, pos.Line, pkgIdent.Name, name)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir: %v", err)
	}
	if scanned == 0 {
		t.Fatal("expected non-zero production Go files scanned")
	}
}
