package persona

import (
	"strconv"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

func TestDefaultLinuxClientIdentity(t *testing.T) {
	const consolePreset = "codex-tui/" + OfficialVersion + " (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; " + OfficialVersion + ")"
	if orig, ua := DefaultLinuxClientIdentity("  "); orig != TUIOriginator || ua != consolePreset {
		t.Fatalf("without an installation id = %q %q, want the console preset", orig, ua)
	}

	seen := map[string]bool{}
	for i := range 200 {
		id := "installation-" + strconv.Itoa(i)
		orig, ua := DefaultLinuxClientIdentity(id)
		if _, again := DefaultLinuxClientIdentity(" " + id + "\n"); again != ua {
			t.Fatalf("%s changed from %q to %q", id, ua, again)
		}
		seen[ua] = true

		name, version, _, _, suffix, ok := codexprim.ParseOfficialUserAgent(ua)
		if !ok || name != orig || version != OfficialVersion || suffix != orig+"; "+OfficialVersion {
			t.Fatalf("%q is no official user agent", ua)
		}
		agent := ResolveAgent(ua, orig, false, "", "")
		if agent.UserAgent != ua || agent.Originator != orig {
			t.Fatalf("resolved to %+v, want %q %q unchanged", agent, orig, ua)
		}
		p := ResolvePersona(agent.UserAgent, agent.Originator, OfficialVersion)
		if p.RuntimeOS != "linux" || p.TLSProfile() != "native" || p.Sandbox != "seccomp" || p.Arch != "x86_64" {
			t.Fatalf("%q resolves to %+v", ua, p)
		}
	}
	if len(seen) != len(linuxPresetOSLabels) {
		t.Fatalf("200 installations use %d identities, want all %d", len(seen), len(linuxPresetOSLabels))
	}
}

func TestStoredLinuxIdentityFollowsTheOfficialVersion(t *testing.T) {
	_, ua := DefaultLinuxClientIdentity("x")
	next := UpgradeFirstPartyUserAgentTo(ua, "9.9.9", false)
	name, version, _, _, suffix, ok := codexprim.ParseOfficialUserAgent(next)
	if !ok || name != TUIOriginator || version != "9.9.9" || suffix != TUIOriginator+"; 9.9.9" {
		t.Fatalf("upgraded to %q", next)
	}
}

func TestAccountsWithoutIdentityKeepTheDesktopDefault(t *testing.T) {
	agent := ResolveAgent("", "", false, "", "")
	if agent.UserAgent != DefaultUserAgent || agent.Originator != DefaultOriginator {
		t.Fatalf("resolved to %+v", agent)
	}
	if got := ResolvePersona(agent.UserAgent, agent.Originator, OfficialVersion).TLSProfile(); got != "rustls" {
		t.Fatalf("TLS profile %q, want rustls", got)
	}
}

func TestRequireProxySetting(t *testing.T) {
	if (*Settings)(nil).EffectiveRequireProxy() || DefaultSettings().EffectiveRequireProxy() {
		t.Fatal("require_proxy must be off by default")
	}
	s, _, err := ParseAndValidateSettings([]byte(`{"require_proxy":true}`))
	if err != nil || !s.EffectiveRequireProxy() {
		t.Fatalf("settings = %+v, %v", s, err)
	}
	if _, _, err := ParseAndValidateSettings([]byte(`{"require_proxy":"yes"}`)); err == nil {
		t.Fatal("a string was accepted")
	}
}
