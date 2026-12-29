package codexprim

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestUUIDPrimitives(t *testing.T) {
	u4 := NewUUIDv4()
	if !IsValidUUID(u4) || !IsUUIDv4(u4) || IsUUIDv7(u4) {
		t.Fatalf("NewUUIDv4() = %q failed version checks", u4)
	}

	u5a := UUIDv5(UUIDNamespaceOID, []byte("codex-thread-test"))
	u5b := UUIDv5(UUIDNamespaceOID, []byte("codex-thread-test"))
	if u5a != u5b || !IsValidUUID(u5a) || IsUUIDv4(u5a) || IsUUIDv7(u5a) {
		t.Fatalf("UUIDv5 mismatch or invalid: %q vs %q", u5a, u5b)
	}
	if _, ver, ok := ParseUUIDBytes(u5a); !ok || ver != 5 {
		t.Fatalf("UUIDv5 version = %d (ok=%v), want 5", ver, ok)
	}

	const ts = int64(1_776_000_123_456)
	u7 := NewUUIDv7At(ts)
	if !IsValidUUID(u7) || !IsUUIDv7(u7) || IsUUIDv4(u7) {
		t.Fatalf("NewUUIDv7At() = %q failed version checks", u7)
	}
	gotTs, ok := ExtractUUIDv7UnixMs(u7)
	if !ok || gotTs != ts {
		t.Fatalf("ExtractUUIDv7UnixMs(%q) = (%d, %v), want (%d, true)", u7, gotTs, ok, ts)
	}

	const nextTs = ts + 5000
	rewritten, ok := RewriteUUIDv7Timestamp(u7, nextTs)
	if !ok || !IsUUIDv7(rewritten) {
		t.Fatalf("RewriteUUIDv7Timestamp failed: %q, %v", rewritten, ok)
	}
	if rwTs, ok := ExtractUUIDv7UnixMs(rewritten); !ok || rwTs != nextTs {
		t.Fatalf("rewritten timestamp = (%d, %v), want (%d, true)", rwTs, ok, nextTs)
	}
	// Random tail bytes must stay identical after timestamp rewrite.
	if u7[14:] != rewritten[14:] {
		t.Fatalf("RewriteUUIDv7Timestamp altered random bits: %q -> %q", u7, rewritten)
	}

	if _, ok := ExtractUUIDv7UnixMs(u4); ok {
		t.Fatalf("ExtractUUIDv7UnixMs should reject UUIDv4")
	}
	if _, ok := RewriteUUIDv7Timestamp("not-a-uuid", nextTs); ok {
		t.Fatalf("RewriteUUIDv7Timestamp should reject invalid UUID")
	}

	if MinPlausibleUUIDv7Ms != 1704067200000 || FallbackEpoch2026Ms != 1767225600000 || MaxFutureUUIDv7SkewMs != 300_000 {
		t.Fatalf("unexpected epoch constants: min=%d fallback=%d skew=%d",
			MinPlausibleUUIDv7Ms, FallbackEpoch2026Ms, MaxFutureUUIDv7SkewMs)
	}
	refNow := FallbackEpoch2026Ms + 60_000
	if !IsPlausibleTimestampMs(MinPlausibleUUIDv7Ms, refNow) {
		t.Fatalf("MinPlausibleUUIDv7Ms should be plausible")
	}
	if IsPlausibleTimestampMs(MinPlausibleUUIDv7Ms-1, refNow) {
		t.Fatalf("timestamp before 2024-01-01 should be rejected")
	}
	if !IsPlausibleTimestampMs(refNow+MaxFutureUUIDv7SkewMs, refNow) {
		t.Fatalf("timestamp at +5m skew boundary should be plausible")
	}
	if IsPlausibleTimestampMs(refNow+MaxFutureUUIDv7SkewMs+1, refNow) {
		t.Fatalf("timestamp beyond +5m skew should be rejected")
	}
	if !IsPlausibleTimestampMs(refNow+10*MaxFutureUUIDv7SkewMs, 0) {
		t.Fatalf("zero refNowMs should disable future-skew ceiling")
	}

	var raw [16]byte
	PutUUIDv7UnixMs(&raw, ts)
	raw[6] = 0x70
	raw[8] = 0x80
	if got, ok := ExtractUUIDv7UnixMs(FormatUUID(raw)); !ok || got != ts {
		t.Fatalf("PutUUIDv7UnixMs round-trip = (%d, %v), want (%d, true)", got, ok, ts)
	}
}

func TestOSFamilyClassification(t *testing.T) {
	if len(LinuxDistroPrefixes) < 45 {
		t.Fatalf("LinuxDistroPrefixes len = %d, want >= 45", len(LinuxDistroPrefixes))
	}
	required := []string{"raspberry pi", "raspbian", "openkylin", "deepin", "kylin"}
	for _, want := range required {
		found := false
		for _, p := range LinuxDistroPrefixes {
			if p == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("LinuxDistroPrefixes missing required entry %q", want)
		}
	}

	cases := []struct {
		ua          string
		wantSeg     string
		wantFamily  string
		wantSandbox string
		wantLinux   bool
	}{
		{
			ua:          "codex-tui/0.179.0 (Mac OS 15.3.0; arm64) Apple_Terminal/455 (codex-tui; 0.179.0)",
			wantSeg:     "mac os 15.3.0",
			wantFamily:  "macos",
			wantSandbox: "seatbelt",
			wantLinux:   false,
		},
		{
			ua:          "codex-tui/0.179.0 (Mac_OS 15.3.0; arm64) Apple_Terminal/455",
			wantSeg:     "mac_os 15.3.0",
			wantFamily:  "macos",
			wantSandbox: "seatbelt",
			wantLinux:   false,
		},
		{
			ua:          "Mac_OS",
			wantSeg:     "",
			wantFamily:  "macos",
			wantSandbox: "seatbelt",
			wantLinux:   false,
		},
		{
			ua:          "codex-tui/0.179.0 (Windows 10.0.22631; x86_64) WindowsTerminal",
			wantSeg:     "windows 10.0.22631",
			wantFamily:  "windows",
			wantSandbox: "windows_sandbox",
			wantLinux:   false,
		},
		{
			ua:          "codex-tui/0.179.0 (Raspberry Pi OS 12.0.0; aarch64) xterm-256color",
			wantSeg:     "raspberry pi os 12.0.0",
			wantFamily:  "linux",
			wantSandbox: "seccomp",
			wantLinux:   true,
		},
		{
			ua:          "codex-tui/0.179.0 (openKylin 2.0; x86_64) xterm-256color",
			wantSeg:     "openkylin 2.0",
			wantFamily:  "linux",
			wantSandbox: "seccomp",
			wantLinux:   true,
		},
		{
			ua:          "codex-tui/0.179.0 (Deepin 23.0; x86_64) xterm-256color",
			wantSeg:     "deepin 23.0",
			wantFamily:  "linux",
			wantSandbox: "seccomp",
			wantLinux:   true,
		},
		{
			ua:          "codex-tui/0.179.0 (Kylin V10; aarch64) xterm-256color",
			wantSeg:     "kylin v10",
			wantFamily:  "linux",
			wantSandbox: "seccomp",
			wantLinux:   true,
		},
		{
			ua:          "curl/8.5.0",
			wantSeg:     "",
			wantFamily:  "",
			wantSandbox: "",
			wantLinux:   false,
		},
	}

	for _, tc := range cases {
		if seg := ExtractUserAgentOSSegment(tc.ua); seg != tc.wantSeg {
			t.Fatalf("ExtractUserAgentOSSegment(%q) = %q, want %q", tc.ua, seg, tc.wantSeg)
		}
		fam := ClassifyOSFamily(tc.ua)
		if fam != tc.wantFamily {
			t.Fatalf("ClassifyOSFamily(%q) = %q, want %q", tc.ua, fam, tc.wantFamily)
		}
		if sb := DefaultSandboxForOSFamily(fam); sb != tc.wantSandbox {
			t.Fatalf("DefaultSandboxForOSFamily(%q) = %q, want %q", fam, sb, tc.wantSandbox)
		}
		if gotLinux := IsLinuxUserAgent(tc.ua); gotLinux != tc.wantLinux {
			t.Fatalf("IsLinuxUserAgent(%q) = %v, want %v", tc.ua, gotLinux, tc.wantLinux)
		}
	}
}

func TestIdentityHelpers(t *testing.T) {
	if pfx, bare := SplitPrefixedSessionKey("compact:019c8000-0000-7000-8000-000000000001"); pfx != "compact" || bare != "019c8000-0000-7000-8000-000000000001" {
		t.Fatalf("SplitPrefixedSessionKey(compact) = (%q, %q)", pfx, bare)
	}
	if pfx, bare := SplitPrefixedSessionKey("019c8000-0000-7000-8000-000000000001:0"); pfx != "" || bare != "019c8000-0000-7000-8000-000000000001:0" {
		t.Fatalf("SplitPrefixedSessionKey(window) = (%q, %q)", pfx, bare)
	}

	if got := WhamUserAgent("codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)", "0.179.0"); got != "codex_cli_rs/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color" {
		t.Fatalf("WhamUserAgent(tui) = %q", got)
	}
	if got := WhamUserAgent("Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)", "0.179.0"); got != "Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown" {
		t.Fatalf("WhamUserAgent(desktop) = %q", got)
	}

	wholeCases := map[string]string{
		"0.179.0":            "0.179.0",
		"0.179.0-alpha.5":    "0.179.0",
		"1.2.3-rc.1+build.9": "1.2.3",
		DefaultDesktopCalVer: DefaultOfficialVersion,
		"26.1300.10000":      DefaultOfficialVersion,
		"":                   DefaultOfficialVersion,
		"invalid":            DefaultOfficialVersion,
	}
	for in, want := range wholeCases {
		if got := WholeClientVersion(in); got != want {
			t.Fatalf("WholeClientVersion(%q) = %q, want %q", in, got, want)
		}
	}

	inst := AccountInstallationID(42)
	if !IsUUIDv4(inst) || inst != AccountInstallationID(42) || inst == AccountInstallationID(43) {
		t.Fatalf("AccountInstallationID invalid: %q", inst)
	}

	h := ShortSHA256Hex("hello", 8)
	if len(h) != 16 {
		t.Fatalf("ShortSHA256Hex len = %d, want 16", len(h))
	}

	validFernet := "gAAAAABn" + strings.Repeat("A", 64)
	if !IsValidOpenAIFernet(validFernet) {
		t.Fatalf("expected valid Fernet token")
	}
	if IsValidOpenAIFernet("Eqgf" + strings.Repeat("A", 80)) {
		t.Fatalf("expected non-Fernet signature to be rejected")
	}

	if got := CanonicalModelSlug("  a/b/GPT-6-Sol "); got != "gpt-6-sol" {
		t.Fatalf("CanonicalModelSlug = %q, want gpt-6-sol", got)
	}
	if got := CanonicalModelSlug("models/gpt-5.6"); got != "gpt-5.6" {
		t.Fatalf("CanonicalModelSlug(models/) = %q, want gpt-5.6", got)
	}

	if got := FormatProxyURL("SOCKS5", "::1", 1080, "alice", "s3cr3t"); got != "socks5://alice:s3cr3t@[::1]:1080" {
		t.Fatalf("FormatProxyURL(ipv6) = %q", got)
	}
	if got := FormatProxyURL("HTTP", "[2001:db8::1]", 8080, "", ""); got != "http://[2001:db8::1]:8080" {
		t.Fatalf("FormatProxyURL(bracketed ipv6) = %q", got)
	}
	if got := FormatProxyURL("http", "", 8080, "", ""); got != "" {
		t.Fatalf("FormatProxyURL(empty host) = %q, want empty", got)
	}

	orig, ver, sys, term, suffix, ok := ParseOfficialUserAgent("Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)")
	if !ok || orig != "Codex Desktop" || ver != "0.179.0" || sys != "Mac OS 15.7.1; arm64" || term != "unknown" || suffix != "Codex Desktop; 26.1215.22330" {
		t.Fatalf("ParseOfficialUserAgent(desktop) = (%q, %q, %q, %q, %q, %v)", orig, ver, sys, term, suffix, ok)
	}
	if _, _, _, _, _, ok := ParseOfficialUserAgent("curl/8.5.0"); ok {
		t.Fatalf("ParseOfficialUserAgent should reject non-official UA")
	}

	if fp := ProxyFingerprint("  "); fp != "direct" {
		t.Fatalf("ProxyFingerprint(blank) = %q, want direct", fp)
	}
	fp1 := ProxyFingerprint("socks5://127.0.0.1:1080")
	fp2 := ProxyFingerprint("SOCKS5://127.0.0.1:1080")
	if len(fp1) != 16 || fp1 != ShortSHA256Hex("socks5://127.0.0.1:1080", 8) || fp1 != fp2 {
		t.Fatalf("ProxyFingerprint mismatch: %q vs %q", fp1, fp2)
	}

	planCases := map[string]string{
		" HC ":       "enterprise",
		"Education":  "edu",
		" Plus ":     "plus",
		"enterprise": "enterprise",
		"":           "",
	}
	for in, want := range planCases {
		if got := NormalizePlanType(in); got != want {
			t.Fatalf("NormalizePlanType(%q) = %q, want %q", in, got, want)
		}
	}

	if LegacyOriginator != "codex_cli_rs" ||
		DefaultSessionPoolSize != 4 || MaxSessionPoolSize != 64 ||
		DefaultSessionTTLMinutes != 240 || MinSessionTTLMinutes != 5 || MaxSessionTTLMinutes != 1440 ||
		DefaultTurnPoolSize != 5 || DefaultTurnTTLMinutes != 10 || MinTurnTTLMinutes != 1 ||
		DefaultWSMaxConnections != 8 || MaxWSMaxConnections != 1024 {
		t.Fatalf("unexpected pool bound constants")
	}

	if !IsValidHeaderValue("codex-tui/0.180.0\txterm") || IsValidHeaderValue("bad\nval") || IsValidHeaderValue("bad\x7f") {
		t.Fatalf("IsValidHeaderValue failed RFC 9110 control char check")
	}

	if DefaultOfficialVersion != "0.180.0" || BundledStatsigClientKey == "" || InternalTLSProfileHeader != "x-sub2api-codex-tls-profile" {
		t.Fatalf("unexpected 0.180.0 identity constants")
	}
	for _, validResp := range []string{
		"resp_" + strings.Repeat("a", 32),
		"resp_" + strings.Repeat("0", 48),
		"resp_" + strings.Repeat("f", 50),
	} {
		if !IsSupportedResponseID(validResp) {
			t.Fatalf("IsSupportedResponseID(%q) = false, want true", validResp)
		}
	}
	for _, badResp := range []string{
		"", "resp_", "resp_" + strings.Repeat("a", 31), "resp_" + strings.Repeat("a", 33),
		"resp_" + strings.Repeat("A", 32), "rs_" + strings.Repeat("a", 50),
	} {
		if IsSupportedResponseID(badResp) {
			t.Fatalf("IsSupportedResponseID(%q) = true, want false", badResp)
		}
	}
}

func TestIsValidOpenAIReasoningID(t *testing.T) {
	valid := []string{
		"rs_0cb8b0d8b354524f016b29c38d9b30dc9376f5406d1f4caff4",
		"rs_0e88285508d70202016b0fb8740b0087d08891dde37cd6f55d",
		"rs_0f49a508f4038132016b2a01169e6c87d0bd2e92e6b751c485",
		"rs_0925667d60b77fd8016b2a0151203c87d1a7dd0d959b331d6d",
	}
	for _, id := range valid {
		if !IsValidOpenAIReasoningID(id) {
			t.Fatalf("IsValidOpenAIReasoningID(%q) = false, want true", id)
		}
	}

	invalid := []string{
		"",
		"rs_",
		"rs_corrupted_downstream_id",
		"rs_019ac000-0000-7000-8000-000000000001",
		"rs_748ffca0622324149d6128a27de886f9ced8fe3dcafd29ed27", // synthetic random 50-hex (version byte 0x9d != 0x01)
		"rs_9f1b0608d416aba46b5b20820b551bc59388f42843938088a4", // synthetic random 50-hex
		"rs_0cb8b0d8b354524f015f0000009b30dc9376f5406d1f4caff4", // timestamp < 0x60000000
		"rs_0cb8b0d8b354524f01910000009b30dc9376f5406d1f4caff4", // timestamp > 0x90000000
		"rs_0CB8B0D8B354524F016B29C38D9B30DC9376F5406D1F4CAFF4", // uppercase hex rejected
		"fc_0cb8b0d8b354524f016b29c38d9b30dc9376f5406d1f4caff4", // wrong prefix
	}
	for _, id := range invalid {
		if IsValidOpenAIReasoningID(id) {
			t.Fatalf("IsValidOpenAIReasoningID(%q) = true, want false", id)
		}
	}
}

func TestSupports0180WireFeaturesAndSaltedInstallationID(t *testing.T) {
	t.Cleanup(func() { SetDeterministicFallbackSaltForTesting("") })

	for _, ver := range []string{"", "  ", "0.180.0", "v0.180.0", "0.180.0-alpha.1", "0.181.2", "1.0.0", "26.1215.22330"} {
		if !Supports0180WireFeatures(ver) {
			t.Fatalf("Supports0180WireFeatures(%q) = false, want true", ver)
		}
	}
	for _, ver := range []string{"0.177.3", "v0.177.3", "0.179.0", "0.179.0-alpha.4", "0.120.1"} {
		if Supports0180WireFeatures(ver) {
			t.Fatalf("Supports0180WireFeatures(%q) = true, want false", ver)
		}
	}

	SetDeterministicFallbackSaltForTesting("")
	procID1 := AccountInstallationID(1)
	procID2 := AccountInstallationID(2)
	legacyID1 := LegacyDeterministicInstallationID(1)
	if !IsUUIDv4(procID1) || !IsUUIDv4(legacyID1) {
		t.Fatalf("expected valid UUIDv4 installation IDs: proc=%q legacy=%q", procID1, legacyID1)
	}
	if procID1 == legacyID1 || procID1 == procID2 || procID1 != AccountInstallationID(1) {
		t.Fatalf("process-salted AccountInstallationID collision or instability: proc1=%q proc2=%q legacy1=%q",
			procID1, procID2, legacyID1)
	}

	SetDeterministicFallbackSaltForTesting("conformance-seed-a")
	detA := AccountInstallationID(1)
	SetDeterministicFallbackSaltForTesting("conformance-seed-b")
	detB := AccountInstallationID(1)
	if !IsUUIDv4(detA) || detA == detB || detA == legacyID1 || detA == procID1 {
		t.Fatalf("SetDeterministicFallbackSaltForTesting failed isolation: detA=%q detB=%q legacy=%q proc=%q",
			detA, detB, legacyID1, procID1)
	}
	SetDeterministicFallbackSaltForTesting("")
	if got := AccountInstallationID(1); got != procID1 {
		t.Fatalf("clearing test fallback salt must restore process-random salt: got=%q want=%q", got, procID1)
	}
}

func TestCollectItemEncryptedHashesAllShapes(t *testing.T) {
	fTop := "gAAAAABnPRIM_TOP____1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	fContent := "gAAAAABnPRIM_CNT____1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	fOutput := "gAAAAABnPRIM_OUT____1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	fItems := "gAAAAABnPRIM_ITM____1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	fStrEFA := "gAAAAABnPRIM_STR____1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	fObjEFA := "gAAAAABnPRIM_OBJ____1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	fArrArg := "gAAAAABnPRIM_ARG____1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	fArrDirect := "gAAAAABnPRIM_DIR____1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"

	item1 := gjson.Parse(fmt.Sprintf(`{
		"type":"function_call",
		"encrypted_content":%q,
		"content":[{"type":"encrypted_content","encrypted_content":%q}],
		"output":[{"type":"encrypted_content","encrypted_content":%q}],
		"content_items":[{"type":"encrypted_content","encrypted_content":%q}],
		"arguments":%q,
		"encrypted_function_args":["message",%q,"missing"]
	}`, fTop, fContent, fOutput, fItems, fmt.Sprintf(`{"message":%q}`, fArrArg), fArrDirect))

	item2 := gjson.Parse(fmt.Sprintf(`{"type":"function_call","encrypted_function_args":%q}`, fStrEFA))
	item3 := gjson.Parse(fmt.Sprintf(`{"type":"function_call","encrypted_function_args":{"a":%q,"b":"not-fernet"}}`, fObjEFA))

	var got []string
	CollectItemEncryptedHashes(item1, &got)
	CollectItemEncryptedHashes(item1, &got) // duplicate call must not add duplicate hashes
	CollectItemEncryptedHashes(item2, &got)
	CollectItemEncryptedHashes(item3, &got)

	want := []string{
		ShortSHA256Hex(fTop, 16),
		ShortSHA256Hex(fContent, 16),
		ShortSHA256Hex(fOutput, 16),
		ShortSHA256Hex(fItems, 16),
		ShortSHA256Hex(fArrArg, 16),
		ShortSHA256Hex(fArrDirect, 16),
		ShortSHA256Hex(fStrEFA, 16),
		ShortSHA256Hex(fObjEFA, 16),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("CollectItemEncryptedHashes =\n%v\nwant:\n%v", got, want)
	}
}
