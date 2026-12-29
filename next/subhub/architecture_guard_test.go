package subhub_test

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/subhub/archtest"
)

const modulePrefix = "github.com/Sub2API-Devs/sup2api/next/subhub/"

var module = archtest.Module{
	ImportPrefix: modulePrefix,
	// hubcore, config, crypto, clibin and webui at the bottom, then valkey, bridge and store, then authz, then httpapi,
	// then hubmain.
	Layers: map[string][]string{
		"hubcore":  {},
		"clibin":   {},
		"webui":    {},
		"config":   {"hubcore"},
		"crypto":   {"hubcore"},
		"bridge":   {"clibin", "hubcore"},
		"valkey":   {"config", "crypto", "hubcore"},
		"store":    {"config", "crypto", "hubcore"},
		"authz":    {"crypto", "store", "valkey"},
		"archtest": {},
		"hubmain":  {"config", "crypto", "httpapi", "hubcore", "store", "valkey"},
		"httpapi":  {"authz", "config", "crypto", "hubcore", "store", "valkey"},
		// Test support: only _test.go files may import it (see TestOnly).
		"bridge/bridgetest": {"bridge"},
	},
	TestOnly: []string{modulePrefix + "bridge/bridgetest", modulePrefix + "archtest"},
	// rust-bridge is a Cargo workspace, web-kit and plugin-ui are frontend.
	SkipDirs: []string{"rust-bridge", "web-kit", "plugin-ui"},
}

func TestStructure(t *testing.T) { module.CheckStructure(t) }

// Everything sent upstream goes through the helper, so bridge dials just the local bridge endpoint; store and valkey
// reach PostgreSQL and Valkey.
var egressRules = archtest.NoEgress().
	Allow("crypto/tls", "store", "valkey").
	Allow("net/http", "bridge").
	Allow("net/http/httputil", "bridge").
	Allow("os/exec", "bridge").
	// crypto only builds the guarded dialer; whoever dials with it is subject to its own module's rules.
	Allow("net", "bridge", "crypto", "store", "valkey").
	Allow("github.com/coder/websocket", "bridge")

func TestOutboundNetworkOnlyThroughTheBridge(t *testing.T) {
	module.CheckEgress(t, egressRules)
	transports := 0
	module.Walk(t, func(f archtest.File) {
		if !f.Test && f.Pkg == "bridge" {
			transports += f.CountUses("net/http", "Transport")
		}
	})
	if transports != 1 {
		t.Errorf("bridge builds %d http.Transport values, want only the loopback one", transports)
	}
}

func TestEgressGuardDetectsDirectConnections(t *testing.T) {
	archtest.CheckEgressCases(t, egressRules, []archtest.EgressCase{
		{Name: "tls import", Pkg: "hubcore", Src: `import "crypto/tls"; var _ tls.Config`},
		{Name: "client literal", Pkg: "httpapi", Src: `import "net/http"; var c = &http.Client{}`},
		{Name: "aliased transport", Pkg: "authz", Src: `import h "net/http"; var c = new(h.Transport)`},
		{Name: "default client", Pkg: "httpapi", Src: `import "net/http"; var _, _ = http.Get("https://upstream.example")`},
		{Name: "dialer", Pkg: "webui", Src: `import "net"; var d net.Dialer`},
		{Name: "websocket", Pkg: "httpapi", Src: `import "github.com/coder/websocket"; var d = websocket.Dial`},
		{Name: "dot import", Pkg: "hubcore", Src: `import . "net/http"; var c Client`},
		{Name: "tls in bridge", Pkg: "bridge", Src: `import _ "crypto/tls"`},
		{Name: "subprocess", Pkg: "hubcore", Src: `import "os/exec"; var c = exec.Command("curl")`},
		{Name: "reverse proxy", Pkg: "httpapi", Src: `import "net/http/httputil"; var p httputil.ReverseProxy`},
		{Name: "raw connect", Pkg: "crypto", Src: `import "syscall"; var c = syscall.Connect`},
		{Name: "grpc", Pkg: "httpapi", Src: `import "google.golang.org/grpc"; var c grpc.ClientConn`},
		{Name: "default client in bridge", Pkg: "bridge", Src: `import "net/http"; var c = http.DefaultClient`},
		{Name: "http.Get in bridge", Pkg: "bridge", Src: `import "net/http"; var _, _ = http.Get("https://upstream.example")`},
		{Name: "bare client in bridge", Pkg: "bridge", Src: `import "net/http"; var c = &http.Client{Timeout: 1}`},
		{Name: "nil transport in bridge", Pkg: "bridge", Src: `import "net/http"; var c = http.Client{Transport: nil}`},
		{Name: "new client in bridge", Pkg: "bridge", Src: `import h "net/http"; var c = new(h.Client)`},
		{Name: "zero client in bridge", Pkg: "bridge", Src: `import "net/http"; var c http.Client`},
		{Name: "start process", Pkg: "hubcore", Src: `import "os"; var p, _ = os.StartProcess("curl", nil, nil)`},
		{Name: "fork in bridge", Pkg: "bridge", Src: `import "syscall"; var p, _ = syscall.ForkExec("curl", nil, nil)`},
		{Name: "inbound server", Pkg: "httpapi", Src: `import "net/http"; var s http.Server; var m = http.MethodGet`, Fine: true},
		{Name: "signal", Pkg: "httpapi", Src: `import "syscall"; var s = syscall.SIGTERM`, Fine: true},
		{Name: "grpc status", Pkg: "httpapi", Src: `import "google.golang.org/grpc/status"; var e = status.Error`, Fine: true},
		{Name: "bridge client", Pkg: "bridge", Src: `import "net/http"; var rt http.RoundTripper; var c *http.Client = &http.Client{Transport: rt}`, Fine: true},
	})
}

// platformWords betray knowledge of one platform. Everything platform specific is a HubIdentity field, an option or
// code of the Hub itself.
var platformWords = []string{
	"codex", "cxh_", "cxhub", "gpt", "openai", "x-subhub-verdict",
	"grok", "xai-", "x.ai", "antigravity", "gemini", "anthropic", "claude",
}

func platformViolations(src []byte) []string {
	var out []string
	for i, line := range strings.Split(strings.ToLower(string(src)), "\n") {
		for _, word := range platformWords {
			if strings.Contains(line, word) {
				out = append(out, strconv.Itoa(i+1)+": "+word)
			}
		}
	}
	return out
}

func TestSubhubIsPlatformNeutral(t *testing.T) {
	module.Walk(t, func(f archtest.File) {
		if f.Test {
			return
		}
		for _, v := range platformViolations(append([]byte(filepath.ToSlash(f.Path)+" "), f.Src...)) {
			t.Errorf("%s:%s is platform specific", f.Path, v)
		}
	})
	for _, bad := range []string{"CODEX_HUB_X", "cxh_ak_", "gpt_accounts", "X-Codex-Hub-User-Id", "X-Subhub-Verdict", "// the Grok client"} {
		if len(platformViolations([]byte(bad))) == 0 {
			t.Errorf("%q was not detected", bad)
		}
	}
}
