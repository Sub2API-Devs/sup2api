package check

import (
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// Only core 0.3.34 and later know accountTypes[].proxyTest and call TestProxy.
func TestProxyTestNeedsHostCompat(t *testing.T) {
	m := minimal()
	m.Capabilities = []manifest.Capability{{ID: manifest.CapPlatformAdapter}}
	m.HostPermissions = []manifest.HostPermission{{ID: "gateway.endpoint"}, {ID: "platform.register"}}
	m.Platforms = []manifest.Platform{validPlatform()}
	m.AccountTypes = []manifest.AccountType{{
		ID: "oauth", Label: manifest.LocalizedText{"en": "OAuth"}, Form: keyForm(m), UpstreamFields: []string{},
		Platforms: []manifest.AccountPlatform{{Platform: "video", Answer: manifest.AnswerPassthrough}},
	}}
	validate := func(hostCompat string, proxyTest bool) error {
		m.HostCompat = hostCompat
		m.AccountTypes[0].ProxyTest = proxyTest
		return Validate(m, nil, ValidateOptions{Tooling: true})
	}
	for _, old := range []string{">=0.3.33 <0.4.0", "^0.3.0", ">=0.1.0 <0.2.0 || >=0.3.34 <0.4.0"} {
		err := validate(old, true)
		fields, _ := Fields(err)
		if len(fields) != 1 || fields[0].Field != "hostCompat" || fields[0].Code != "incompatible" ||
			!strings.Contains(fields[0].Message, "accountTypes[oauth].proxyTest") || !strings.Contains(fields[0].Message, ">=0.3.34") {
			t.Errorf("hostCompat %q: %v, want incompatible alone", old, fields)
		}
		if err := validate(old, false); err != nil {
			t.Errorf("hostCompat %q without proxyTest: %v", old, codes(err))
		}
	}
	for _, ok := range []string{">=0.3.34 <0.4.0", "^0.3.34", ">=0.3.40 <0.4.0"} {
		if err := validate(ok, true); err != nil {
			t.Errorf("hostCompat %q: %v", ok, codes(err))
		}
	}
	if c := codes(validate("nonsense", true)); c["hostCompat"] == "incompatible" {
		t.Errorf("a malformed hostCompat is reported as too old: %v", c)
	}
	m.Capabilities = nil
	if c := codes(validate(">=0.3.34 <0.4.0", true)); c["accountTypes"] != "missing_capability" {
		t.Errorf("without %s: %v", manifest.CapPlatformAdapter, c)
	}
}
