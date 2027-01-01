package persona

import (
	"encoding/json"
	"testing"
)

// The client identity of every mix of hub and account settings. The wanted values are literals recorded with the code
// from before the hub identity became mandatory: nobody's identity may change.
func TestIdentityMatrixIsUnchanged(t *testing.T) {
	const (
		tui     = "codex-tui/0.150.0 (Ubuntu 24.04; x86_64) xterm-256color (codex-tui; 0.150.0)"
		cli     = "Codex CLI/0.140.0 (Windows 10.0.26100; x86_64) WindowsTerminal"
		legacy  = "codex-tui/0.174.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.174.0)"
		desktop = "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)"
		tuiNow  = "codex-tui/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color (codex-tui; 0.180.0)"
		cliNow  = "Codex CLI/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal"
	)
	accounts := []struct {
		name, ua, originator string
		pinned               bool
	}{
		{name: "empty"},
		{name: "only originator", originator: "codex_exec"},
		{name: "unofficial user agent", ua: "my-client/1.0"},
		// What an account chose wins over every hub setting.
		{name: "only user agent", ua: cli},
		{name: "both", ua: tui, originator: "codex-tui"},
		{name: "both pinned", ua: tui, originator: "codex-tui", pinned: true},
		{name: "both unofficial", ua: "my-client/1.0", originator: "my-client"},
	}
	type identity [2]string // user agent, originator
	own := []identity{{cliNow, "Codex CLI"}, {tuiNow, "codex-tui"}, {tui, "codex-tui"}, {"my-client/1.0", "my-client"}}

	for _, hub := range []struct {
		name string
		doc  map[string]any
		want [3]identity // of the first three accounts
	}{
		{"missing", map[string]any{}, [3]identity{{desktop, "Codex Desktop"}, {desktop, "codex_exec"}, {"my-client/1.0", "Codex Desktop"}}},
		{"empty", map[string]any{"user_agent": "", "originator": ""}, [3]identity{{desktop, "Codex Desktop"}, {desktop, "codex_exec"}, {"my-client/1.0", "Codex Desktop"}}},
		{"only originator", map[string]any{"originator": "codex_vscode"}, [3]identity{{desktop, "codex_vscode"}, {desktop, "codex_exec"}, {"my-client/1.0", "codex_vscode"}}},
		{"only user agent", map[string]any{"user_agent": tui}, [3]identity{{tuiNow, "codex-tui"}, {tuiNow, "codex_exec"}, {"my-client/1.0", "Codex Desktop"}}},
		{"both", map[string]any{"user_agent": tui, "originator": "codex_exec"}, [3]identity{{tuiNow, "codex_exec"}, {tuiNow, "codex_exec"}, {"my-client/1.0", "codex_exec"}}},
		{"former default", map[string]any{"user_agent": legacy}, [3]identity{{desktop, "Codex Desktop"}, {desktop, "codex_exec"}, {"my-client/1.0", "Codex Desktop"}}},
	} {
		raw, err := json.Marshal(hub.doc)
		if err != nil {
			t.Fatal(err)
		}
		s, norm, err := ParseAndValidateSettings(raw)
		if err != nil || norm != nil {
			t.Fatalf("hub %s: rewritten to %s, %v", hub.name, norm, err)
		}
		want := append(hub.want[:], own...)
		for i, acc := range accounts {
			got := ResolveAgent(acc.ua, acc.originator, acc.pinned, s.UserAgent, s.Originator)
			if (identity{got.UserAgent, got.Originator}) != want[i] {
				t.Errorf("hub %s, account %s: %q %q, want %q", hub.name, acc.name, got.UserAgent, got.Originator, want[i])
			}
		}
	}
}

func TestSettingsIdentityDefaults(t *testing.T) {
	for doc, want := range map[string][2]string{
		`{}`:                                {DefaultUserAgent, DefaultOriginator},
		`{"user_agent":"","originator":""}`: {DefaultUserAgent, DefaultOriginator},
		`{"originator":"mine"}`:             {DefaultUserAgent, "mine"},
		`{"user_agent":"mine/1"}`:           {"mine/1", ""}, // no Codex Desktop slips in
	} {
		s, _, err := ParseAndValidateSettings([]byte(doc))
		if err != nil || s.UserAgent != want[0] || s.Originator != want[1] {
			t.Errorf("%s: %+v, %v", doc, s, err)
		}
	}
	if s := DefaultSettings(); s.UserAgent != DefaultUserAgent || s.Originator != DefaultOriginator || s.Timezone != "server" {
		t.Errorf("defaults = %+v", s)
	}
	for doc, ok := range map[string]bool{
		`{}`: true, `{"originator":""}`: true, `{"user_agent":"mine/1"}`: true, `{"configured_user_agent":"","user_agent":"mine/1"}`: true,
		`{"user_agent":""}`: false, `{"user_agent":"  "}`: false, `{"default_user_agent":""}`: false, `{"configured_user_agent":""}`: false,
	} {
		if err := CheckSubmittedIdentity([]byte(doc)); (err == nil) != ok {
			t.Errorf("submitted %s: %v", doc, err)
		}
	}
}

func TestSettingsTimezone(t *testing.T) {
	for _, tz := range []string{"server", "UTC", "Etc/UTC", "Asia/Shanghai"} {
		s, norm, err := ParseAndValidateSettings([]byte(`{"timezone":"` + tz + `"}`))
		if err != nil || s.Timezone != tz || norm != nil {
			t.Errorf("%s: %+v, %s, %v", tz, s, norm, err)
		}
	}
	for _, tz := range []string{"", "Local", "CST", "UTC+8", "proxy", "global", "Mars/Olympus"} {
		if _, _, err := ParseAndValidateSettings([]byte(`{"timezone":"` + tz + `"}`)); err == nil {
			t.Errorf("%q was accepted", tz)
		}
	}
	_, norm, err := ParseAndValidateSettings([]byte(`{"timezone":"server","server_timezone":"Etc/UTC"}`))
	if err != nil || string(norm) != `{"timezone":"server"}` {
		t.Errorf("echoed answer = %s, %v", norm, err)
	}
}
