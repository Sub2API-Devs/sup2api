package persona

import (
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// The settings page shows the same strings (ui/native/src/globalIdentity.spec.ts).
const (
	macDesktopUA = "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)"
	linuxCLIUA   = "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"
)

func TestDefaultSettingsIdentityAndTelemetry(t *testing.T) {
	def := DefaultSettings()
	if def.UserAgent != macDesktopUA || def.Originator != "Codex Desktop" ||
		DefaultUserAgent != macDesktopUA || DefaultOriginator != "Codex Desktop" {
		t.Errorf("default identity = (%q, %q)", def.UserAgent, def.Originator)
	}
	if def.EffectiveTelemetryEnabled() || (*Settings)(nil).EffectiveTelemetryEnabled() {
		t.Error("telemetry is on by default")
	}
	if on, _, err := ParseAndValidateSettings([]byte(`{"telemetry_enabled":true}`)); err != nil || !on.EffectiveTelemetryEnabled() {
		t.Errorf("telemetry turned on: %+v, %v", on, err)
	}
}

func TestSubmittedIdentity(t *testing.T) {
	for name, tc := range map[string]struct{ raw, ua, originator string }{
		"left out":          {`{"session_pool_size":9}`, DefaultUserAgent, DefaultOriginator},
		"only a User-Agent": {`{"user_agent":"` + linuxCLIUA + `"}`, linuxCLIUA, ""},
		"empty originator":  {`{"user_agent":"` + linuxCLIUA + `","originator":""}`, linuxCLIUA, ""},
		"both":              {`{"user_agent":"ua/1","originator":"ops"}`, "ua/1", "ops"},
		"only originator":   {`{"originator":"ops"}`, DefaultUserAgent, "ops"},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, err := ParseSubmittedSettings([]byte(tc.raw))
			if err != nil || s.UserAgent != tc.ua || s.Originator != tc.originator {
				t.Errorf("got %+v, %v", s, err)
			}
		})
	}
	for _, raw := range []string{`{"user_agent":""}`, `{"user_agent":"  ","originator":"ops"}`} {
		_, _, err := ParseSubmittedSettings([]byte(raw))
		fe, ok := pluginsdk.AsFieldErrors(err)
		if !ok || len(fe) != 1 || fe[0].GetField() != "user_agent" || fe[0].GetCode() != "required" ||
			!strings.Contains(fe[0].GetMessage(), "is required / user_agent 不能为空") {
			t.Errorf("%s: %v", raw, err)
		}
	}
	// What an earlier version stored still loads, and resolves to the built-in identity.
	s, _, err := ParseAndValidateSettings([]byte(`{"user_agent":"","originator":""}`))
	if err != nil || s.ResolveDefaultAgent() != (Agent{UserAgent: DefaultUserAgent, Originator: DefaultOriginator}) {
		t.Errorf("stored empty identity: %+v, %v", s, err)
	}
}

func TestMergeSettingsKeepsTheIdentity(t *testing.T) {
	current := DefaultSettings()
	current.UserAgent, current.Originator, current.TurnPoolSize = linuxCLIUA, "", 11
	got, err := MergeSettings(current, []byte(`{"session_pool_size":9}`))
	if err != nil || got.UserAgent != linuxCLIUA || got.Originator != "" || got.TurnPoolSize != 11 || got.SessionPoolSize != 9 {
		t.Errorf("merged %+v, %v", got, err)
	}
}
