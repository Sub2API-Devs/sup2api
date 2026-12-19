package telemetry

import "testing"

func TestResolvePersona(t *testing.T) {
	cases := []struct {
		name        string
		ua          string
		orig        string
		ver         string
		wantVer     string
		wantOrig    string
		wantCliName string
		wantCliVer  string
		wantRPC     string
		wantWham    string
		wantRT      string
		wantOtel    string
		wantOSVer   string
		wantArch    string
		wantRArch   string
		wantSand    string
	}{
		{
			name:        "ubuntu tui default",
			ua:          "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)",
			orig:        "",
			ver:         "0.179.0",
			wantVer:     "0.179.0",
			wantOrig:    "codex-tui",
			wantCliName: "codex-tui",
			wantCliVer:  "0.179.0",
			wantRPC:     "in_process",
			wantWham:    "codex_cli_rs/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color",
			wantRT:      "linux",
			wantOtel:    "Ubuntu",
			wantOSVer:   "24.4.0",
			wantArch:    "x86_64",
			wantRArch:   "x86_64",
			wantSand:    "seccomp",
		},
		{
			name:        "debian arm64",
			ua:          "codex-tui/0.179.0 (Debian 13.0.0; aarch64) xterm-256color (codex-tui; 0.179.0)",
			orig:        "codex-tui",
			ver:         "0.179.0",
			wantVer:     "0.179.0",
			wantOrig:    "codex-tui",
			wantCliName: "codex-tui",
			wantCliVer:  "0.179.0",
			wantRPC:     "in_process",
			wantWham:    "codex_cli_rs/0.179.0 (Debian 13.0.0; aarch64) xterm-256color",
			wantRT:      "linux",
			wantOtel:    "Debian",
			wantOSVer:   "13.0.0",
			wantArch:    "aarch64",
			wantRArch:   "aarch64",
			wantSand:    "seccomp",
		},
		{
			name:        "macos apple silicon",
			ua:          "codex-tui/0.179.0 (Mac OS 15.3.0; arm64) Apple_Terminal/455 (codex-tui; 0.179.0)",
			orig:        "codex-tui",
			ver:         "0.179.0",
			wantVer:     "0.179.0",
			wantOrig:    "codex-tui",
			wantCliName: "codex-tui",
			wantCliVer:  "0.179.0",
			wantRPC:     "in_process",
			wantWham:    "codex_cli_rs/0.179.0 (Mac OS 15.3.0; arm64) Apple_Terminal/455",
			wantRT:      "macos",
			wantOtel:    "Mac_OS",
			wantOSVer:   "15.3.0",
			wantArch:    "arm64",
			wantRArch:   "aarch64",
			wantSand:    "seatbelt",
		},
		{
			name:        "windows x86_64",
			ua:          "codex-tui/0.179.0 (Windows 10.0.22631; x86_64) WindowsTerminal (codex-tui; 0.179.0)",
			orig:        "",
			ver:         "",
			wantVer:     "0.179.0",
			wantOrig:    "codex-tui",
			wantCliName: "codex-tui",
			wantCliVer:  "0.179.0",
			wantRPC:     "in_process",
			wantWham:    "codex_cli_rs/0.179.0 (Windows 10.0.22631; x86_64) WindowsTerminal",
			wantRT:      "windows",
			wantOtel:    "Windows",
			wantOSVer:   "10.0.22631",
			wantArch:    "x86_64",
			wantRArch:   "x86_64",
			wantSand:    "windows_sandbox",
		},
		{
			name:        "arch rolling release",
			ua:          "codex_cli_rs/0.179.0 (Arch Linux Rolling Release; x86_64) kitty",
			orig:        "",
			ver:         "0.179.0",
			wantVer:     "0.179.0",
			wantOrig:    "codex-tui",
			wantCliName: "codex-tui",
			wantCliVer:  "0.179.0",
			wantRPC:     "in_process",
			wantWham:    "codex_cli_rs/0.179.0 (Arch Linux Rolling Release; x86_64) kitty",
			wantRT:      "linux",
			wantOtel:    "Arch_Linux",
			wantOSVer:   "Rolling Release",
			wantArch:    "x86_64",
			wantRArch:   "x86_64",
			wantSand:    "seccomp",
		},
		{
			name:        "codex desktop macos space-bearing originator",
			ua:          "Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
			orig:        "",
			ver:         "0.179.0",
			wantVer:     "0.179.0",
			wantOrig:    "Codex Desktop",
			wantCliName: "Codex Desktop",
			wantCliVer:  "26.1215.22330",
			wantRPC:     "stdio",
			wantWham:    "codex_cli_rs/0.179.0 (Mac OS 15.7.1; arm64) unknown",
			wantRT:      "macos",
			wantOtel:    "Mac_OS",
			wantOSVer:   "15.7.1",
			wantArch:    "arm64",
			wantRArch:   "aarch64",
			wantSand:    "seatbelt",
		},
		{
			name:        "codex desktop windows",
			ua:          "Codex Desktop/0.179.0 (Windows 10.0.26100; x86_64) unknown (Codex Desktop; 26.1215.22330)",
			orig:        "Codex Desktop",
			ver:         "0.179.0",
			wantVer:     "0.179.0",
			wantOrig:    "Codex Desktop",
			wantCliName: "Codex Desktop",
			wantCliVer:  "26.1215.22330",
			wantRPC:     "stdio",
			wantWham:    "codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) unknown",
			wantRT:      "windows",
			wantOtel:    "Windows",
			wantOSVer:   "10.0.26100",
			wantArch:    "x86_64",
			wantRArch:   "x86_64",
			wantSand:    "windows_sandbox",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := ResolvePersona(tc.ua, tc.orig, tc.ver)
			if p.AppVersion != tc.wantVer {
				t.Fatalf("AppVersion = %q, want %q", p.AppVersion, tc.wantVer)
			}
			if p.Originator != tc.wantOrig {
				t.Fatalf("Originator = %q, want %q", p.Originator, tc.wantOrig)
			}
			if p.ClientName != tc.wantCliName {
				t.Fatalf("ClientName = %q, want %q", p.ClientName, tc.wantCliName)
			}
			if p.ClientVersion != tc.wantCliVer {
				t.Fatalf("ClientVersion = %q, want %q", p.ClientVersion, tc.wantCliVer)
			}
			if p.RPCTransport != tc.wantRPC {
				t.Fatalf("RPCTransport = %q, want %q", p.RPCTransport, tc.wantRPC)
			}
			if p.WhamUserAgent != tc.wantWham {
				t.Fatalf("WhamUserAgent = %q, want %q", p.WhamUserAgent, tc.wantWham)
			}
			if p.RuntimeOS != tc.wantRT {
				t.Fatalf("RuntimeOS = %q, want %q", p.RuntimeOS, tc.wantRT)
			}
			if p.OtelOS != tc.wantOtel {
				t.Fatalf("OtelOS = %q, want %q", p.OtelOS, tc.wantOtel)
			}
			if p.OSVersion != tc.wantOSVer {
				t.Fatalf("OSVersion = %q, want %q", p.OSVersion, tc.wantOSVer)
			}
			if p.Arch != tc.wantArch {
				t.Fatalf("Arch = %q, want %q", p.Arch, tc.wantArch)
			}
			if p.RuntimeArch() != tc.wantRArch {
				t.Fatalf("RuntimeArch() = %q, want %q", p.RuntimeArch(), tc.wantRArch)
			}
			if p.Sandbox != tc.wantSand {
				t.Fatalf("Sandbox = %q, want %q", p.Sandbox, tc.wantSand)
			}
			if p.ColsBucket != "80-119" || p.RowsBucket != "24-39" {
				t.Fatalf("buckets = (%q, %q), want (80-119, 24-39)", p.ColsBucket, p.RowsBucket)
			}
		})
	}
}

func TestProxyFingerprint(t *testing.T) {
	if fp := ProxyFingerprint(""); fp != "direct" {
		t.Fatalf("empty proxy = %q, want direct", fp)
	}
	if fp := ProxyFingerprint("   "); fp != "direct" {
		t.Fatalf("blank proxy = %q, want direct", fp)
	}
	fpLower := ProxyFingerprint("socks5://127.0.0.1:1080")
	fpUpper := ProxyFingerprint("SOCKS5://127.0.0.1:1080")
	if len(fpLower) != 16 || fpLower != fpUpper {
		t.Fatalf("scheme normalization mismatch: %q vs %q", fpLower, fpUpper)
	}
	fpOther := ProxyFingerprint("socks5://127.0.0.1:1081")
	if fpLower == fpOther {
		t.Fatalf("distinct proxies collided: %q", fpLower)
	}
}

func TestIsManagedConfigPlan(t *testing.T) {
	allowed := []string{
		"business", "ent26", "hc_consumption", "law", "finserv",
		"enterprise_cbp_automation", "enterprise_cbp_usage_based",
		"enterprise", "edu", "edu_plus", "edu_pro", "sci", "sci_plus",
	}
	for _, plan := range allowed {
		if !IsManagedConfigPlan(plan) {
			t.Fatalf("plan %q should be eligible for managed config bundle", plan)
		}
	}
	excluded := []string{"", "free", "go", "plus", "pro", "prolite", "promax", "team", "self_serve_business_prolite"}
	for _, plan := range excluded {
		if IsManagedConfigPlan(plan) {
			t.Fatalf("plan %q must NOT trigger wham/config/bundle", plan)
		}
	}
}

func TestBoundedOriginatorTagValue(t *testing.T) {
	cases := map[string]string{
		"Codex Desktop": "codex_desktop",
		"codex desktop": "codex_desktop",
		"Codex_Desktop": "codex_desktop",
		"codex_desktop": "codex_desktop",
		"codex-tui":     "codex-tui",
		"codex_cli_rs":  "codex_cli_rs",
		"codex_vscode":  "codex_vscode",
		"unknown-app":   "other",
		"":              "other",
	}
	for in, want := range cases {
		if got := BoundedOriginatorTagValue(in); got != want {
			t.Fatalf("BoundedOriginatorTagValue(%q) = %q, want %q", in, got, want)
		}
	}
}
