package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"slices"
	"strconv"
	"testing"
)

// EgressRule restricts one imported package.
type EgressRule struct {
	Names   []string // identifiers that open connections or start processes; nil forbids the import itself
	Allowed []string // packages the rule does not apply to
	Always  []string // identifiers forbidden in the allowed packages too
}

// EgressRules are the rules by import path.
type EgressRules map[string]EgressRule

// processWide use net/http's shared transport, which honors HTTP_PROXY and dials any host with Go's own fingerprint.
var processWide = []string{"DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"}

// Outbound network and DNS belong to the Hub's local bridge. A name looked up here would tell the resolver of this host
// what the bridge reaches through an account's proxy, and an unconnected packet socket sends anywhere.
var (
	netDials   = []string{"Dial", "DialTimeout", "DialTCP", "DialUDP", "DialIP", "DialUnix", "Dialer"}
	netPackets = []string{"ListenPacket", "ListenUDP", "ListenMulticastUDP", "ListenIP"}
	netLookups = []string{
		"LookupHost", "LookupIP", "LookupAddr", "LookupCNAME", "LookupMX", "LookupNS", "LookupSRV", "LookupTXT", "LookupPort",
		"ResolveIPAddr", "ResolveTCPAddr", "ResolveUDPAddr", "DefaultResolver", "Resolver",
	}
)

// NoEgress returns the rules of a module that opens no connection and starts no process of its own.
func NoEgress() EgressRules {
	return EgressRules{
		"crypto/tls":                            {},
		"github.com/refraction-networking/utls": {},
		"net/http":                              {Names: append([]string{"Client", "Transport"}, processWide...), Always: processWide},
		"net/http/httputil":                     {},
		"os/exec":                               {},
		"os":                                    {Names: []string{"StartProcess"}},
		"syscall":                               {Names: []string{"Connect", "ForkExec", "StartProcess", "Exec"}},
		"net":                                   {Names: slices.Concat(netDials, netPackets, netLookups)},
		"golang.org/x/net/http2":                {},
		"golang.org/x/net/proxy":                {},
		"golang.org/x/net/websocket":            {},
		"golang.org/x/oauth2":                   {},
		"google.golang.org/grpc":                {},
		"github.com/coder/websocket":            {Names: []string{"Dial"}},
		"github.com/gorilla/websocket":          {},
	}
}

// Allow lets pkgs import and use dep.
func (r EgressRules) Allow(dep string, pkgs ...string) EgressRules {
	rule := r[dep]
	rule.Allowed = append(slices.Clone(rule.Allowed), pkgs...)
	r[dep] = rule
	return r
}

// Violations returns what a file of package pkg does against the rules.
func (r EgressRules) Violations(pkg string, af *ast.File) []string {
	var out []string
	restricted := make(map[string][]string) // local package name -> forbidden identifiers
	for _, imp := range af.Imports {
		dep, _ := strconv.Unquote(imp.Path.Value)
		rule, ok := r[dep]
		if !ok {
			continue
		}
		names, allowed := rule.Names, slices.Contains(rule.Allowed, pkg)
		if allowed && rule.Always == nil {
			continue
		}
		if allowed {
			names = rule.Always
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

// CheckEgress reports the production files of m that break rules, test support left out.
func (m Module) CheckEgress(t *testing.T, rules EgressRules) {
	t.Helper()
	m.Walk(t, func(f File) {
		if f.Test || m.testSupport(m.ImportPrefix+f.Pkg) {
			return
		}
		for _, violation := range rules.Violations(f.Pkg, f.AST) {
			t.Errorf("%s: %s", f.Path, violation)
		}
	})
}

// EgressCase is a file body of package Pkg that the rules must reject, or accept when it is Fine.
type EgressCase struct {
	Name, Pkg, Src string
	Fine           bool
}

// CheckEgressCases makes sure that rules catch what they are there for.
func CheckEgressCases(t *testing.T, rules EgressRules, cases []EgressCase) {
	t.Helper()
	for _, tc := range cases {
		af, err := parser.ParseFile(token.NewFileSet(), tc.Name, "package p; "+tc.Src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := rules.Violations(tc.Pkg, af); (len(got) == 0) != tc.Fine {
			t.Errorf("%s in %s: violations %v, want none: %v", tc.Name, tc.Pkg, got, tc.Fine)
		}
	}
}

// CountUses counts the uses of dep's identifier name in f.
func (f File) CountUses(dep, name string) int {
	n := 0
	for _, imp := range f.AST.Imports {
		if have, _ := strconv.Unquote(imp.Path.Value); have != dep {
			continue
		}
		local := path.Base(dep)
		if imp.Name != nil {
			local = imp.Name.Name
		}
		ast.Inspect(f.AST, func(node ast.Node) bool {
			if sel, ok := node.(*ast.SelectorExpr); ok && identName(sel.X) == local && sel.Sel.Name == name {
				n++
			}
			return true
		})
	}
	return n
}

// bareClients reports every http.Client value without an explicit Transport: such a client falls back to
// http.DefaultTransport. Pointer types are fine.
func bareClients(httpName string, af *ast.File) []string {
	var out []string
	fine := make(map[ast.Expr]bool)
	ast.Inspect(af, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.StarExpr:
			fine[n.X] = true
		case *ast.CompositeLit:
			fine[n.Type] = slices.ContainsFunc(n.Elts, setsTransport)
		case *ast.SelectorExpr:
			if identName(n.X) == httpName && n.Sel.Name == "Client" && !fine[n] {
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
