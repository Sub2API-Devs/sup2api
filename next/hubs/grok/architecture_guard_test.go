package grokhub_test

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/subhub/archtest"
)

const (
	modulePrefix = "github.com/Sub2API-Devs/sup2api/next/hubs/grok/"
	sharedPrefix = "github.com/Sub2API-Devs/sup2api/next/subhub/"
)

var module = archtest.Module{
	ImportPrefix: modulePrefix,
	SharedPrefix: sharedPrefix,
	// The layers of this module.
	Layers: map[string][]string{
		"internal/identity":   {},
		"internal/migrations": {},
		"internal/webui":      {},
		"internal/grok":       {},
		"internal/session":    {},
		"internal/config":     {"internal/grok", "internal/identity"},
		"internal/clibin":     {"internal/identity"},
		"internal/bridge":     {"internal/clibin", "internal/identity"},
		"internal/store":      {"internal/grok", "internal/identity", "internal/migrations"},
		"internal/engine":     {"internal/grok", "internal/identity", "internal/session", "internal/store"},
		"internal/httpapi":    {"internal/engine", "internal/grok", "internal/identity", "internal/store", "internal/webui"},
		// Test support: only _test.go files may import it (see TestOnly).
		"internal/bridge/bridgetest":         {},
		"internal/bridge/bridgetest/fakecli": {"internal/bridge/bridgetest", "internal/identity"},
		"cmd/grok-hub": {
			"internal/bridge",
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
		"internal/identity":                  {"hubcore"},
		"internal/webui":                     {"webui"},
		"internal/config":                    {"config"},
		"internal/clibin":                    {"clibin"},
		"internal/bridge":                    {"bridge"},
		"internal/bridge/bridgetest":         {"bridge", "bridge/bridgetest"},
		"internal/bridge/bridgetest/fakecli": {"bridge/bridgetest"},
		"internal/store":                     {"crypto", "store"},
		"internal/grok":                      {"hubcore"},
		"internal/session":                   {"hubcore", "valkey"},
		"internal/engine":                    {"bridge", "crypto", "hubcore", "valkey"},
		"internal/httpapi":                   {"authz", "bridge", "config", "crypto", "httpapi", "hubcore", "valkey"},
		"cmd/grok-hub":                       {"authz", "bridge", "hubmain"},
	},
	TestOnly: []string{modulePrefix + "internal/bridge/bridgetest", sharedPrefix + "bridge/bridgetest", sharedPrefix + "archtest"},
}

func TestStructure(t *testing.T) { module.CheckStructure(t) }

// No production package may open connections or start processes: everything sent to xAI goes through sub2api-grok-cli, which
// subhub/bridge starts and dials, and PostgreSQL and Valkey are reached through subhub/store and subhub/valkey.
var egressRules = archtest.NoEgress()

func TestOutboundNetworkOnlyThroughTheBridge(t *testing.T) {
	module.CheckEgress(t, egressRules)
	starts := 0
	module.Walk(t, func(f archtest.File) {
		n := f.CountUses(sharedPrefix+"bridge", "Start")
		if f.Test || n == 0 {
			return
		}
		starts += n
		// It adds the redaction prefixes, environment and compression rule of this Hub.
		if f.Pkg != "internal/bridge" {
			t.Errorf("%s starts its own outbound bridge; use internal/bridge.Start", f.Path)
		}
	})
	if starts != 1 {
		t.Errorf("the module starts %d outbound bridges, want the one in internal/bridge", starts)
	}
}

func TestEgressGuardDetectsDirectConnections(t *testing.T) {
	archtest.CheckEgressCases(t, egressRules, []archtest.EgressCase{
		{Name: "tls import", Pkg: "internal/engine", Src: `import "crypto/tls"; var _ tls.Config`},
		{Name: "client literal", Pkg: "internal/httpapi", Src: `import "net/http"; var c = &http.Client{}`},
		{Name: "aliased transport", Pkg: "internal/session", Src: `import h "net/http"; var c = new(h.Transport)`},
		{Name: "default client", Pkg: "cmd/grok-hub", Src: `import "net/http"; var _, _ = http.Get("https://grok.com")`},
		{Name: "dialer", Pkg: "internal/webui", Src: `import "net"; var d net.Dialer`},
		{Name: "websocket", Pkg: "internal/httpapi", Src: `import "github.com/coder/websocket"; var d = websocket.Dial`},
		{Name: "dot import", Pkg: "internal/engine", Src: `import . "net/http"; var c Client`},
		{Name: "tls in bridge", Pkg: "internal/bridge", Src: `import _ "crypto/tls"`},
		{Name: "subprocess", Pkg: "internal/engine", Src: `import "os/exec"; var c = exec.Command("curl")`},
		{Name: "reverse proxy", Pkg: "internal/httpapi", Src: `import "net/http/httputil"; var p httputil.ReverseProxy`},
		{Name: "raw connect", Pkg: "internal/grok", Src: `import "syscall"; var c = syscall.Connect`},
		{Name: "grpc", Pkg: "internal/httpapi", Src: `import "google.golang.org/grpc"; var c grpc.ClientConn`},
		{Name: "default client in bridge", Pkg: "internal/bridge", Src: `import "net/http"; var c = http.DefaultClient`},
		{Name: "http.Get in bridge", Pkg: "internal/bridge", Src: `import "net/http"; var _, _ = http.Get("https://grok.com")`},
		{Name: "any client in bridge", Pkg: "internal/bridge", Src: `import "net/http"; var rt http.RoundTripper; var c = &http.Client{Transport: rt}`},
		{Name: "dialer in store", Pkg: "internal/store", Src: `import "net"; var d net.Dialer`},
		{Name: "tls in store", Pkg: "internal/store", Src: `import "crypto/tls"; var _ tls.Config`},
		{Name: "websocket in bridge", Pkg: "internal/bridge", Src: `import "github.com/coder/websocket"; var d = websocket.Dial`},
		{Name: "start process", Pkg: "internal/engine", Src: `import "os"; var p, _ = os.StartProcess("curl", nil, nil)`},
		{Name: "inbound server", Pkg: "cmd/grok-hub", Src: `import "net/http"; var s http.Server; var m = http.MethodGet`, Fine: true},
		{Name: "signal", Pkg: "cmd/grok-hub", Src: `import "syscall"; var s = syscall.SIGTERM`, Fine: true},
		{Name: "grpc status", Pkg: "internal/httpapi", Src: `import "google.golang.org/grpc/status"; var e = status.Error`, Fine: true},
	})
}
