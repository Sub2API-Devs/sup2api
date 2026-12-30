package antigravityhub_test

import (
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
		"internal/transport":   {"internal/identity"},
		"internal/acp":         {"internal/identity"},
		"internal/acp/agytest": {},
		"internal/engine":      {"internal/acp", "internal/identity", "internal/transport"},
		"internal/httpapi":     {"internal/engine", "internal/identity", "internal/store", "internal/webui"},
		"cmd/antigravity-hub": {
			"internal/acp",
			"internal/config",
			"internal/engine",
			"internal/httpapi",
			"internal/identity",
			"internal/store",
			"internal/transport",
		},
	},
	// The same for the shared core: persistence, sessions and outbound connections stay with the packages that own
	// them. Packages not listed here may import none of it.
	Shared: map[string][]string{
		"internal/identity":   {"hubcore"},
		"internal/webui":      {"webui"},
		"internal/config":     {"config"},
		"internal/store":      {"crypto", "store"},
		"internal/transport":  {"crypto", "hubcore"},
		"internal/acp":        {"hubcore"},
		"internal/engine":     {"hubcore", "valkey"},
		"internal/httpapi":    {"authz", "config", "crypto", "httpapi", "hubcore", "valkey"},
		"cmd/antigravity-hub": {"authz", "hubmain", "valkey"},
	},
	TestOnly: []string{sharedPrefix + "bridge/bridgetest", sharedPrefix + "archtest", modulePrefix + "internal/acp/agytest"},
}

func TestStructure(t *testing.T) { module.CheckStructure(t) }

const (
	transportPkg = "internal/transport" // the only package that dials: uTLS, HTTP/2, account proxies
	acpPkg       = "internal/acp"       // the only package that starts processes: the managed `agy acp` pool
)

// PostgreSQL and Valkey are reached through subhub/store and subhub/valkey.
func egressRules() archtest.EgressRules {
	rules := archtest.NoEgress().
		Allow("crypto/tls", transportPkg).
		Allow("github.com/refraction-networking/utls", transportPkg).
		Allow("net/http", transportPkg).
		Allow("net", transportPkg).
		Allow("golang.org/x/net/http2", transportPkg).
		Allow("golang.org/x/net/proxy", transportPkg).
		Allow("os/exec", acpPkg)
	// This Hub sends without the shared helper.
	rules[sharedPrefix+"bridge"] = archtest.EgressRule{}
	rules[sharedPrefix+"clibin"] = archtest.EgressRule{}
	return rules
}

func TestOutboundNetworkOnlyThroughTransportAndACP(t *testing.T) {
	module.CheckEgress(t, egressRules())
}

func TestEgressGuardDetectsDirectConnections(t *testing.T) {
	archtest.CheckEgressCases(t, egressRules(), []archtest.EgressCase{
		{Name: "tls in engine", Pkg: "internal/engine", Src: `import "crypto/tls"; var _ tls.Config`},
		{Name: "utls in engine", Pkg: "internal/engine", Src: `import utls "github.com/refraction-networking/utls"; var _ utls.Config`},
		{Name: "client in httpapi", Pkg: "internal/httpapi", Src: `import "net/http"; var c = &http.Client{}`},
		{Name: "dialer in acp", Pkg: "internal/acp", Src: `import "net"; var d net.Dialer`},
		{Name: "subprocess in transport", Pkg: "internal/transport", Src: `import "os/exec"; var c = exec.Command("curl")`},
		{Name: "start process in acp", Pkg: "internal/acp", Src: `import "os"; var p, _ = os.StartProcess("agy", nil, nil)`},
		{Name: "default client in transport", Pkg: "internal/transport", Src: `import "net/http"; var c = http.DefaultClient`},
		{Name: "bare client in transport", Pkg: "internal/transport", Src: `import "net/http"; var c = &http.Client{Timeout: 1}`},
		{Name: "shared bridge", Pkg: "cmd/antigravity-hub", Src: `import "github.com/Sub2API-Devs/sup2api/next/subhub/bridge"; var c bridge.Config`},
		{Name: "dot import in transport", Pkg: "internal/transport", Src: `import . "net/http"; var c Client`},
		{Name: "utls in transport", Pkg: "internal/transport", Src: `import utls "github.com/refraction-networking/utls"; var _ utls.Config`, Fine: true},
		{Name: "dialer in transport", Pkg: "internal/transport", Src: `import "net"; var d net.Dialer`, Fine: true},
		{Name: "explicit client", Pkg: "internal/transport", Src: `import "net/http"; var rt http.RoundTripper; var c = &http.Client{Transport: rt}`, Fine: true},
		{Name: "agy in acp", Pkg: "internal/acp", Src: `import "os/exec"; var c = exec.Command("agy", "acp")`, Fine: true},
		{Name: "inbound server", Pkg: "internal/httpapi", Src: `import "net/http"; var s http.Server; var m = http.MethodGet`, Fine: true},
	})
}
