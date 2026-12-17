package codex

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/tidwall/gjson"
)

// Official Codex CLI wire constants (`openai/codex`, `codex-rs` 0.178.0):
//
//   - login/src/auth/default_client.rs: DEFAULT_ORIGINATOR = "codex_cli_rs",
//     User-Agent "{originator}/{version} ({os_type} {os_version}; {arch}) {term}"
//     plus " ({suffix})" once a client initialized the app server
//   - tui/src/app_server_connection.rs, app-server initialize_processor.rs:
//     the TUI initializes its app server as client "codex-tui", which sets
//     the process originator to "codex-tui" and the User-Agent suffix to
//     "codex-tui; {version}" (the default this plugin emulates)
//   - model-provider-info/src/lib.rs: version = CARGO_PKG_VERSION ("0.178.0")
//   - core/src/client.rs & codex-api/src/requests/headers.rs: session-id,
//     thread-id, x-client-request-id, x-codex-installation-id, x-codex-window-id,
//     x-codex-turn-metadata, x-codex-beta-features, x-codex-routing-hint,
//     x-codex-exclude, x-codex-exclude-stream-fields
//   - core/src/responses_metadata.rs & turn_metadata.rs: client_metadata and
//     ASCII-escaped x-codex-turn-metadata JSON (<= 8096 bytes).

const (
	// OfficialOriginator is the originator of the official interactive TUI
	// (its app-server client name), the plugin's default identity.
	OfficialOriginator = "codex-tui"
	// LegacyOriginator is `DEFAULT_ORIGINATOR` in `codex-rs`, the plugin's
	// default before it emulated the TUI; a stored value equal to it is read
	// as unset (legacyDefaultAgent).
	LegacyOriginator = "codex_cli_rs"
	// OfficialVersion is `CARGO_PKG_VERSION` of `codex-rs` (`0.178.0`).
	OfficialVersion = "0.178.0"
	// OfficialBetaFeatures is the default `x-codex-beta-features` header value.
	OfficialBetaFeatures = "remote_compaction_v2"
	// OfficialExclude and OfficialExcludeStreamFields match `build_responses_headers`
	// and `with_default_stream_exclusions` in `codex-rs/core/src/client.rs`.
	OfficialExclude             = "tools,usage.attribution"
	OfficialExcludeStreamFields = "delta.sequence_number,reasoning.added.encrypted_content"

	maxTurnMetadataBytes = 8096
	bodyHashSampleBytes  = 4096
)

var linuxDistroPrefixes = []string{
	"linux", "ubuntu", "debian", "arch", "fedora", "alpine", "rocky", "alma",
	"redhat", "red hat", "centos", "nixos", "opensuse", "suse", "manjaro",
	"mint", "pop", "kali", "gentoo", "endeavouros", "cachyos", "zorin",
	"elementary", "raspbian", "wolfi", "void", "alpaquita", "alt linux",
	"amazon linux", "aosc", "artix", "bluefin", "garuda", "instantos",
	"mabox", "mariner", "nobara", "uos", "opencloudos", "euleros", "oracle linux",
	"pikaos", "solus", "ultramarine",
}

var knownTurnMetadataKeys = map[string]bool{
	"installation_id":                true,
	"session_id":                     true,
	"thread_id":                      true,
	"parent_thread_id":               true,
	"forked_from_thread_id":          true,
	"turn_id":                        true,
	"parent_turn_id":                 true,
	"root_turn_id":                   true,
	"window_id":                      true,
	"window_number":                  true,
	"context_window_id":              true,
	"request_kind":                   true,
	"history_initialization":         true,
	"thread_source":                  true,
	"turn_trigger":                   true,
	"sandbox":                        true,
	"auto_review_enabled":            true,
	"node_repl_auto_review_required": true,
	"node_repl_disabled":             true,
	"turn_started_at_unix_ms":        true,
	"analytics_enabled":              true,
	"model":                          true,
	"reasoning_effort":               true,
	"agent_name":                     true,
	"sandbox_mode":                   true,
	"tool_namespaces_info":           true,
	"workspace_kind":                 true,
}

// defaultUserAgent formats `{originator}/{version} ({os_type} {os_version}; {arch}) {terminal}`
// matching `codex-rs/login/src/auth/default_client.rs:get_codex_user_agent()` using the
// real host OS version, CPU architecture, and terminal environment (zero hardware IDs).
func defaultUserAgent() string {
	osLabel := detectHostOSLabel()
	term := detectTerminalFrom(os.LookupEnv)
	if term == "unknown" {
		term = defaultPresetTerminalForGOOS(runtime.GOOS)
	}
	return formatCodexUserAgent(OfficialOriginator, osLabel, officialArch(), term)
}

// formatCodexUserAgent is get_codex_user_agent() for a process whose app
// server was initialized by client originator (the TUI: "codex-tui"):
// "{originator}/{version} ({os}; {arch}) {terminal} ({originator}; {version})".
func formatCodexUserAgent(originator, osLabel, arch, term string) string {
	candidate := originator + "/" + OfficialVersion + " (" + osLabel + "; " + arch + ") " + term +
		" (" + originator + "; " + OfficialVersion + ")"
	return sanitizeUserAgentASCII(candidate)
}

// appServerUserAgent is the User-Agent the official TUI's background app
// server sends before any client initialized it, as on its start-up
// accounts check (golden-0.174.0/codex-tui/ws-direct): the process default
// originator codex_cli_rs and no client suffix, with ua's version, OS and
// terminal. A User-Agent not in the official shape is kept as it is.
func appServerUserAgent(ua string) string {
	m := officialUserAgentRE.FindStringSubmatch(strings.TrimSpace(ua))
	if m == nil {
		return ua
	}
	return LegacyOriginator + "/" + m[1] + " (" + m[2] + ") " + m[3]
}

// officialUserAgentRE splits "{originator}/{version} ({os}; {arch}) {terminal}"
// with an optional " ({client}; {version})" suffix.
var officialUserAgentRE = regexp.MustCompile(`^[^/\s]+/([^\s(/]+) \(([^()]*)\) ([^\s()]+)(?: \([^()]*\))?$`)

// officialVersionUserAgentRE is officialUserAgentRE for the official
// originators (codex-tui, codex_cli_rs), capturing the parts around the two
// versions: the originator, " ({os}; {arch}) {terminal}" and the suffix's
// client.
var officialVersionUserAgentRE = regexp.MustCompile(`^(codex-tui|codex_cli_rs)/[^\s(/]+( \([^()]*\) [^\s()]+)(?: \(([^();]*); [^()]*\))?$`)

// withOfficialVersion names OfficialVersion in a User-Agent of the official
// shape and originator (both the "{originator}/{version}" prefix and the
// " ({client}; {version})" suffix), whatever version it was saved with: the
// request's version header and wire schemas are always OfficialVersion's,
// so a saved User-Agent follows the plugin's upgrades. Any other
// User-Agent is kept as it is (docs/PLUGIN-CODEX.md §47.3).
func withOfficialVersion(ua string) string {
	m := officialVersionUserAgentRE.FindStringSubmatchIndex(ua)
	if m == nil {
		return ua
	}
	out := ua[m[2]:m[3]] + "/" + OfficialVersion + ua[m[4]:m[5]]
	if m[6] >= 0 {
		out += " (" + ua[m[6]:m[7]] + "; " + OfficialVersion + ")"
	}
	return out
}

// isLegacyDefaultUserAgent reports whether ua is, character for character,
// the plugin's former default User-Agent on this host (osinfo_legacy.go).
func isLegacyDefaultUserAgent(ua string) bool {
	return legacyDefaultUserAgents[strings.TrimSpace(ua)]
}

func defaultPresetTerminalForGOOS(goos string) string {
	switch goos {
	case "darwin":
		return "Apple_Terminal/455"
	case "windows":
		return "WindowsTerminal"
	default:
		return "xterm-256color"
	}
}

func officialArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			return "arm64"
		}
		return "aarch64"
	case "386":
		return "x86"
	default:
		return runtime.GOARCH
	}
}

// detectTerminalFrom mirrors the terminal token detection in
// `codex-rs/terminal-detection/src/lib.rs:user_agent()`.
func detectTerminalFrom(lookup func(string) (string, bool)) string {
	nonEmpty := func(k string) (string, bool) {
		v, ok := lookup(k)
		if !ok {
			return "", false
		}
		v = strings.TrimSpace(v)
		return v, v != ""
	}

	if tp, ok := nonEmpty("TERM_PROGRAM"); ok && !strings.EqualFold(tp, "tmux") {
		if ver, vok := nonEmpty("TERM_PROGRAM_VERSION"); vok {
			return sanitizeTerminalToken(tp + "/" + ver)
		}
		return sanitizeTerminalToken(tp)
	}
	if _, ok := nonEmpty("GHOSTTY_RESOURCES_DIR"); ok {
		return "Ghostty"
	}
	if ver, ok := lookup("WEZTERM_VERSION"); ok {
		ver = strings.TrimSpace(ver)
		if ver == "" {
			return "WezTerm"
		}
		return sanitizeTerminalToken("WezTerm/" + ver)
	}
	if _, ok := lookup("ITERM_SESSION_ID"); ok {
		return "iTerm.app"
	}
	if _, ok := lookup("ITERM_PROFILE"); ok {
		return "iTerm.app"
	}
	if _, ok := lookup("ITERM_PROFILE_NAME"); ok {
		return "iTerm.app"
	}
	if _, ok := lookup("KITTY_WINDOW_ID"); ok {
		return "kitty"
	}
	if term, ok := lookup("TERM"); ok && strings.Contains(strings.ToLower(term), "kitty") {
		return "kitty"
	}
	if _, ok := lookup("ALACRITTY_SOCKET"); ok {
		return "Alacritty"
	}
	if term, ok := lookup("TERM"); ok && strings.EqualFold(strings.TrimSpace(term), "alacritty") {
		return "Alacritty"
	}
	if ver, ok := lookup("KONSOLE_VERSION"); ok {
		ver = strings.TrimSpace(ver)
		if ver == "" {
			return "Konsole"
		}
		return sanitizeTerminalToken("Konsole/" + ver)
	}
	if _, ok := lookup("GNOME_TERMINAL_SCREEN"); ok {
		return "gnome-terminal"
	}
	if ver, ok := lookup("VTE_VERSION"); ok {
		ver = strings.TrimSpace(ver)
		if ver == "" {
			return "VTE"
		}
		return sanitizeTerminalToken("VTE/" + ver)
	}
	if _, ok := lookup("WT_SESSION"); ok {
		return "WindowsTerminal"
	}
	if term, ok := nonEmpty("TERM"); ok {
		return sanitizeTerminalToken(term)
	}
	return "unknown"
}

func sanitizeTerminalToken(raw string) string {
	var sb strings.Builder
	sb.Grow(len(raw))
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' || r == '/' {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('_')
		}
	}
	if sb.Len() == 0 {
		return "unknown"
	}
	return sb.String()
}

func sanitizeUserAgentASCII(candidate string) string {
	var sb strings.Builder
	sb.Grow(len(candidate))
	for _, r := range candidate {
		if r >= ' ' && r <= '~' {
			sb.WriteByte(byte(r))
		} else {
			sb.WriteByte('_')
		}
	}
	res := strings.TrimSpace(sb.String())
	if res == "" {
		return OfficialOriginator + "/" + OfficialVersion
	}
	return res
}

func parseMacOSProductVersion(plist string) string {
	_, rest, ok := strings.Cut(plist, "<key>ProductVersion</key>")
	if !ok {
		return ""
	}
	_, afterOpen, ok := strings.Cut(rest, "<string>")
	if !ok {
		return ""
	}
	ver, _, ok := strings.Cut(afterOpen, "</string>")
	if !ok {
		return ""
	}
	return strings.TrimSpace(ver)
}

// turnIdentity holds the account-salted Codex CLI installation, session,
// thread, window, turn, lineage, sandbox and prompt-cache identifiers for one
// outbound request.
type turnIdentity struct {
	Salt               string
	ApiKeyID           int64
	NowMs              int64
	TurnTimestampMs    int64
	RawClientThreadID  string
	SessionPrefix      string
	Sandbox            string
	ExplicitSandbox    string
	InstallationID     string
	SessionID          string
	HeaderSessionID    string
	ThreadID           string
	TurnID             string
	SaltedParentThread string
	SaltedParentTurn   string
	SaltedRootTurn     string
	Subagent           string
	WindowNumber       int
	WindowID           string
	ContextWindowID    string
	PromptCacheKey     string
}

// userAgentSystem is the lower-cased `<os_type> <os_version>` of the
// `(<os_type> <os_version>; <arch>)` segment of a User-Agent string, "" when
// it has none.
func userAgentSystem(ua string) string {
	search := ua
	if slash := strings.IndexByte(ua, '/'); slash >= 0 {
		search = ua[slash+1:]
	}
	open := strings.IndexByte(search, '(')
	if open < 0 {
		open = strings.IndexByte(ua, '(')
		if open < 0 {
			return ""
		}
		search = ua
	}
	rest := search[open+1:]
	closeIdx := strings.IndexByte(rest, ')')
	if closeIdx < 0 {
		return ""
	}
	sysPart := strings.ToLower(strings.TrimSpace(rest[:closeIdx]))
	if semi := strings.IndexByte(sysPart, ';'); semi >= 0 {
		sysPart = strings.TrimSpace(sysPart[:semi])
	}
	return sysPart
}

// explicitSandboxForUserAgent maps the system of a User-Agent string
// (userAgentSystem) to the matching `codex-rs` sandbox identifier
// (`"seatbelt"` for macOS, `"windows"` for Windows, `"landlock"` for Linux
// distributions), or `""` when no recognized OS token is present.
func explicitSandboxForUserAgent(ua string) string {
	sysPart := userAgentSystem(ua)
	switch {
	case strings.HasPrefix(sysPart, "mac os"),
		strings.HasPrefix(sysPart, "macos"),
		strings.HasPrefix(sysPart, "darwin"):
		return "seatbelt"
	case strings.HasPrefix(sysPart, "windows"):
		return "windows"
	case strings.Contains(sysPart, "linux"):
		return "landlock"
	}
	for _, p := range linuxDistroPrefixes {
		if strings.HasPrefix(sysPart, p) {
			return "landlock"
		}
	}
	return ""
}

// isLinuxUserAgent reports whether the system of ua is Linux or a known
// Linux distribution: the only User-Agents an account or the settings may
// save, as the bundled helper's TLS fingerprint is the official Linux
// build's (docs/PLUGIN-CODEX.md §47). The console checks the same rule
// (ui/native/src/uaPresets.ts isLinuxUserAgent).
func isLinuxUserAgent(ua string) bool {
	return explicitSandboxForUserAgent(ua) == "landlock"
}

func sandboxForUserAgent(ua string) (sandbox, explicit string) {
	if exp := explicitSandboxForUserAgent(ua); exp != "" {
		return exp, exp
	}
	return hostSandbox(), ""
}

func (ids turnIdentity) effectiveSandbox() string {
	if ids.Sandbox != "" {
		return ids.Sandbox
	}
	return hostSandbox()
}

func sandboxOSFamily(s string) string {
	switch s {
	case "seatbelt":
		return "macos"
	case "windows", "windows_elevated":
		return "windows"
	case "landlock", "bwrap", "linux_bubblewrap":
		return "linux"
	default:
		return ""
	}
}

func alignTurnSandbox(rawClientSandbox string, ids turnIdentity) string {
	eff := ids.effectiveSandbox()
	trimmed := strings.TrimSpace(rawClientSandbox)
	if trimmed == "" {
		return eff
	}
	// Non-official proxy aliases ("seccomp", "linux") normalize to `eff`.
	if trimmed == "seccomp" || trimmed == "linux" {
		return eff
	}
	target := ids.ExplicitSandbox
	if target == "" {
		target = eff
	}
	inFam := sandboxOSFamily(trimmed)
	targetFam := sandboxOSFamily(target)
	if inFam != "" && targetFam != "" && inFam != targetFam {
		return target
	}
	return trimmed
}

// uuidNamespaceOID is RFC 9562 `NameSpace_OID` (`6ba7b812-9dad-11d1-80b4-00c04fd430c8`),
// used by `codex-rs/thread-context-ids/src/lib.rs` to derive UUIDv5 prompt item IDs
// (`msg_<uuidv5>`, `at_<uuidv5>`) from `thread_id` and item content.
var uuidNamespaceOID = [16]byte{
	0x6b, 0xa7, 0xb8, 0x12,
	0x9d, 0xad,
	0x11, 0xd1,
	0x80, 0xb4,
	0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8,
}

const (
	minPlausibleUUIDv7Ms = 946_684_800_000   // 2000-01-01T00:00:00Z
	fallbackEpoch2026Ms  = 1_767_225_600_000 // 2026-01-01T00:00:00Z
	fallbackSpanMs       = 60 * 86_400_000   // 60 days in ms
)

// installationID returns the account's deterministic UUIDv4 installation ID,
// never exposing the raw numeric account ID.
func installationID(accountID int64) string {
	return hashedUUID("codex-installation:"+strconv.FormatInt(accountID, 10), 0x40)
}

// accountFixedSalt derives the permanent cryptographic salt for one account
// from its persisted `installation_id` (or deterministic fallback) and `accountID`.
func accountFixedSalt(accountID int64, savedInstallID string) (salt, baseInstallID string) {
	baseInstallID = strings.TrimSpace(savedInstallID)
	if baseInstallID == "" {
		baseInstallID = installationID(accountID)
	}
	sum := sha256.Sum256([]byte("sub2api-codex-salt:v1:" + baseInstallID + ":" + strconv.FormatInt(accountID, 10)))
	return hex.EncodeToString(sum[:16]), baseInstallID
}

func formatUUIDBytes(b [16]byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// parseUUIDBytes parses a canonical 36-byte hyphenated UUID string.
func parseUUIDBytes(s string) (out [16]byte, version byte, ok bool) {
	s = strings.TrimSpace(s)
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return out, 0, false
	}
	var hexBuf [32]byte
	copy(hexBuf[0:8], s[0:8])
	copy(hexBuf[8:12], s[9:13])
	copy(hexBuf[12:16], s[14:18])
	copy(hexBuf[16:20], s[19:23])
	copy(hexBuf[20:32], s[24:36])
	if _, err := hex.Decode(out[:], hexBuf[:]); err != nil {
		return [16]byte{}, 0, false
	}
	if (out[8] & 0xc0) != 0x80 {
		return [16]byte{}, 0, false
	}
	return out, out[6] >> 4, true
}

func isUUIDv4(s string) bool {
	_, ver, ok := parseUUIDBytes(s)
	return ok && ver == 4
}

func extractUUIDv7TimestampMs(b [16]byte) int64 {
	return int64(b[0])<<40 | int64(b[1])<<32 | int64(b[2])<<24 |
		int64(b[3])<<16 | int64(b[4])<<8 | int64(b[5])
}

func putUUIDv7TimestampMs(b *[16]byte, tsMs int64) {
	b[0] = byte(tsMs >> 40)
	b[1] = byte(tsMs >> 32)
	b[2] = byte(tsMs >> 24)
	b[3] = byte(tsMs >> 16)
	b[4] = byte(tsMs >> 8)
	b[5] = byte(tsMs)
}

// uuidV5Bytes computes RFC 9562 Section 5.5 UUIDv5 (`SHA-1(ns || name)`).
func uuidV5Bytes(ns [16]byte, name []byte) [16]byte {
	h := sha1.New()
	h.Write(ns[:])
	h.Write(name)
	var sum [20]byte
	h.Sum(sum[:0])
	var out [16]byte
	copy(out[:], sum[:16])
	out[6] = (out[6] & 0x0f) | 0x50
	out[8] = (out[8] & 0x3f) | 0x80
	return out
}

// threadContentUUIDv5 mirrors `codex-rs/thread-context-ids/src/lib.rs:45-68`:
// `Uuid::new_v5(&Uuid::new_v5(&Uuid::NAMESPACE_OID, thread_id), content)`.
func threadContentUUIDv5(threadID string, content []byte) string {
	ns := uuidV5Bytes(uuidNamespaceOID, []byte(threadID))
	return formatUUIDBytes(uuidV5Bytes(ns, content))
}

// saltedUUIDv4 hashes a client key under `(salt, apiKeyID, domain)` into a UUIDv4.
func saltedUUIDv4(salt string, apiKeyID int64, domain, raw string) string {
	canon := strings.TrimSpace(raw)
	if _, _, ok := parseUUIDBytes(canon); ok {
		canon = strings.ToLower(canon)
	}
	return hashedUUID(salt+":"+strconv.FormatInt(apiKeyID, 10)+":"+domain+":"+canon, 0x40)
}

// saltedUUIDv5 hashes an arbitrary UUIDv5 under `(salt, apiKeyID)` into a UUIDv5.
func saltedUUIDv5(salt string, apiKeyID int64, raw string) string {
	canon := strings.ToLower(strings.TrimSpace(raw))
	return hashedUUID(salt+":"+strconv.FormatInt(apiKeyID, 10)+":uuid5:"+canon, 0x50)
}

// saltedEntityUUIDv7 maps any thread, session, parent/fork thread, context-window,
// turn, parent/root turn, or client item UUID into a single unified per-account
// UUIDv7 space so every equality (`session_id == thread_id` on root threads,
// `child.session_id == child.parent_thread_id == root.thread_id` on subagents,
// `root_turn_id == turn_id` on root turns, `child.parent_turn_id == parent.turn_id`)
// and every chronological timestamp ordering (`bytes[0..6]`) is 100% preserved.
func saltedEntityUUIDv7(salt string, apiKeyID int64, raw string, explicitTsMs, nowMs int64) string {
	canon := strings.TrimSpace(raw)
	var tsMs int64
	if parsed, ver, ok := parseUUIDBytes(canon); ok {
		canon = strings.ToLower(canon)
		if ver == 7 {
			if origTs := extractUUIDv7TimestampMs(parsed); origTs >= minPlausibleUUIDv7Ms {
				tsMs = origTs
			}
		}
	}
	sum := sha256.Sum256([]byte(salt + ":" + strconv.FormatInt(apiKeyID, 10) + ":entity:" + canon))
	if tsMs == 0 {
		if explicitTsMs >= minPlausibleUUIDv7Ms {
			tsMs = explicitTsMs
		} else {
			tsMs = fallbackEpoch2026Ms + int64(binary.BigEndian.Uint32(sum[0:4]))%fallbackSpanMs
			if nowMs >= minPlausibleUUIDv7Ms && tsMs > nowMs-60_000 {
				tsMs = nowMs - 60_000
			}
		}
	}
	var out [16]byte
	copy(out[:], sum[:16])
	putUUIDv7TimestampMs(&out, tsMs)
	out[6] = (out[6] & 0x0f) | 0x70
	out[8] = (out[8] & 0x3f) | 0x80
	return formatUUIDBytes(out)
}

// splitPrefixedSessionKey detects official internal derived session keys of the
// form `"{internal_source}:{parent_thread_id}"` (`core/src/client.rs:815-819`,
// e.g. `"compact:<uuid>"` or `"memory_consolidation:<uuid>"`).
func splitPrefixedSessionKey(raw string) (prefix, rhs string, ok bool) {
	s := strings.TrimSpace(raw)
	idx := strings.IndexByte(s, ':')
	if idx <= 0 || idx >= len(s)-1 {
		return "", "", false
	}
	p, r := s[:idx], strings.TrimSpace(s[idx+1:])
	if r == "" {
		return "", "", false
	}
	if _, err := strconv.Atoi(r); err == nil {
		// `<thread_id>:<window_number>` is a window ID, not an internal session prefix.
		return "", "", false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLower {
			return "", "", false
		}
		if !isLower && !isDigit && c != '_' && c != '-' {
			return "", "", false
		}
	}
	return p, r, true
}

func saltSessionOrPrefixedID(salt string, apiKeyID int64, raw string, explicitTsMs, nowMs int64) string {
	if prefix, rhs, ok := splitPrefixedSessionKey(raw); ok {
		return prefix + ":" + saltedEntityUUIDv7(salt, apiKeyID, rhs, explicitTsMs, nowMs)
	}
	return saltedEntityUUIDv7(salt, apiKeyID, raw, explicitTsMs, nowMs)
}

// parseClientWindowSuffix splits `<thread_id>:<window_number>` if present.
func parseClientWindowSuffix(windowID string) (int, bool) {
	idx := strings.LastIndexByte(strings.TrimSpace(windowID), ':')
	if idx <= 0 {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(windowID[idx+1:]))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func inboundHeader(headers map[string]string, name string) string {
	if len(headers) == 0 {
		return ""
	}
	if v, ok := headers[name]; ok {
		return strings.TrimSpace(v)
	}
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func deriveTurnIdentity(accountID, apiKeyID int64, body []byte) turnIdentity {
	return deriveTurnIdentityAt(accountID, apiKeyID, "", body, 0)
}

func deriveTurnIdentityWithInstall(accountID, apiKeyID int64, customInstallID string, body []byte) turnIdentity {
	return deriveTurnIdentityAt(accountID, apiKeyID, customInstallID, body, 0)
}

func deriveTurnIdentityAt(accountID, apiKeyID int64, customInstallID string, body []byte, nowMs int64) turnIdentity {
	return deriveTurnIdentityFull(accountID, apiKeyID, customInstallID, nil, body, nowMs)
}

type rawTurnInputs struct {
	clientPCK       string
	anchorSeed      string
	activeTurnSeed  string
	activeTurnIdx   int
	clientInst      string
	clientThr       string
	clientSess      string
	clientTurn      string
	clientWin       string
	clientCtxWin    string
	rawParentThread string
	rawParentTurn   string
	rawRootTurn     string
	subagent        string
	turnStartedMs   int64
	tmWindowNum     int
	hasTMWindowNum  bool
}

func extractRawTurnInputs(body []byte, inboundHeaders map[string]string) rawTurnInputs {
	root := parseBytesReadOnly(body)
	cm := root.Get("client_metadata")
	var tm gjson.Result
	if rawTM := cm.Get("x-codex-turn-metadata"); rawTM.Type == gjson.String && gjson.Valid(rawTM.Str) {
		tm = gjson.Parse(rawTM.Str)
	} else if hdrTM := inboundHeader(inboundHeaders, "x-codex-turn-metadata"); hdrTM != "" && gjson.Valid(hdrTM) {
		tm = gjson.Parse(hdrTM)
	}

	hdrThr := inboundHeader(inboundHeaders, "thread-id")
	hdrSess := inboundHeader(inboundHeaders, "session-id")
	clientPCK := strings.TrimSpace(root.Get("prompt_cache_key").Str)
	bodySess := firstNonEmpty(cm.Get("session_id").Str, tm.Get("session_id").Str)
	clientSess := bodySess
	if clientSess == "" && (clientPCK == "" || hdrThr != "") {
		clientSess = hdrSess
	}
	clientThr := firstNonEmpty(cm.Get("thread_id").Str, tm.Get("thread_id").Str, hdrThr)
	clientTurn := firstNonEmpty(cm.Get("turn_id").Str, tm.Get("turn_id").Str)

	var anchorSeed string
	if clientThr == "" && clientSess == "" && clientPCK == "" {
		anchorSeed = deriveConversationAnchorSeed(body, root)
	}
	var activeTurnSeed string
	var activeTurnIdx int
	if clientTurn == "" {
		activeTurnIdx, activeTurnSeed = deriveActiveUserTurnSeed(body, root)
	}

	var turnStartedMs int64
	if tsField := tm.Get("turn_started_at_unix_ms"); tsField.Type == gjson.Number && tsField.Int() >= minPlausibleUUIDv7Ms {
		turnStartedMs = tsField.Int()
	}
	var tmWindowNum int
	var hasTMWindowNum bool
	if wn := tm.Get("window_number"); wn.Type == gjson.Number && wn.Int() >= 0 {
		tmWindowNum = int(wn.Int())
		hasTMWindowNum = true
	}

	return rawTurnInputs{
		clientPCK:       clientPCK,
		anchorSeed:      anchorSeed,
		activeTurnSeed:  activeTurnSeed,
		activeTurnIdx:   activeTurnIdx,
		clientInst:      firstNonEmpty(cm.Get("x-codex-installation-id").Str, tm.Get("installation_id").Str),
		clientThr:       clientThr,
		clientSess:      clientSess,
		clientTurn:      clientTurn,
		clientWin:       firstNonEmpty(cm.Get("x-codex-window-id").Str, tm.Get("window_id").Str, inboundHeader(inboundHeaders, "x-codex-window-id")),
		clientCtxWin:    strings.TrimSpace(tm.Get("context_window_id").Str),
		rawParentThread: firstNonEmpty(cm.Get("x-codex-parent-thread-id").Str, tm.Get("parent_thread_id").Str, inboundHeader(inboundHeaders, "x-codex-parent-thread-id")),
		rawParentTurn:   firstNonEmpty(cm.Get("parent_turn_id").Str, tm.Get("parent_turn_id").Str),
		rawRootTurn:     firstNonEmpty(cm.Get("root_turn_id").Str, tm.Get("root_turn_id").Str),
		subagent:        firstNonEmpty(cm.Get("x-openai-subagent").Str, inboundHeader(inboundHeaders, "x-openai-subagent")),
		turnStartedMs:   turnStartedMs,
		tmWindowNum:     tmWindowNum,
		hasTMWindowNum:  hasTMWindowNum,
	}
}

// deriveActiveUserTurnSeed locates the last non-`<environment_context>` `user`
// message in `input` so tool-call continuation requests within the same user turn
// keep the exact same `turn_id` and `root_turn_id` (matching official `codex` CLI),
// while advancing to a new `turn_id` as soon as a new user message is appended.
func deriveActiveUserTurnSeed(body []byte, root gjson.Result) (int, string) {
	in := root.Get("input")
	switch {
	case in.Type == gjson.String:
		raw := sliceOfResult(body, in)
		if len(raw) <= 1024 && strings.TrimSpace(in.Str) == "" {
			return 0, ""
		}
		if len(raw) <= maxPromptScanItemSample && isSyntheticUserContextText(in.Str) {
			return 0, ""
		}
		return 0, "uturn:0:" + bodyDigestSeed(raw)
	case in.IsObject():
		if isActiveUserTurnItem(body, in) {
			return 0, "uturn:0:" + bodyDigestSeed(sliceOfResult(body, in))
		}
		return 0, ""
	case in.IsArray():
		lastIdx := -1
		var lastItem gjson.Result
		idx := 0
		in.ForEach(func(_, item gjson.Result) bool {
			if isActiveUserTurnItem(body, item) {
				lastIdx = idx
				lastItem = item
			}
			idx++
			return true
		})
		if lastIdx < 0 {
			return 0, ""
		}
		return lastIdx, "uturn:" + strconv.Itoa(lastIdx) + ":" + bodyDigestSeed(sliceOfResult(body, lastItem))
	default:
		return 0, ""
	}
}

func isActiveUserTurnItem(body []byte, item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	typ := item.Get("type").Str
	if typ != "" && typ != "message" {
		return false
	}
	if item.Get("role").Str != "user" {
		return false
	}
	contentStr := anchorMessageContent(body, item.Get("content"))
	return contentStr != "" && !isSyntheticUserContextText(contentStr)
}

// deriveConversationAnchorSeed hashes the immutable prefix of a conversation
// (`model`, `tools`, top-level `instructions`, leading `system`/`developer`
// messages, and the first non-`<environment_context>` `user` message) so clients
// that omit `prompt_cache_key`, `thread_id`, and `session_id` (such as
// `/v1/chat/completions`) keep a stable `thread_id`, `session_id`, and
// `prompt_cache_key` across turns while each turn still gets its own `turn_id`.
func deriveConversationAnchorSeed(body []byte, root gjson.Result) string {
	h := sha256.New()
	h.Write([]byte("sub2api-conv-anchor:v1\x00model:"))
	h.Write([]byte(canonicalModelSlug(root.Get("model").Str)))
	h.Write([]byte{0})

	if tools := root.Get("tools"); tools.IsArray() {
		rawTools := sliceOfResult(body, tools)
		if len(rawTools) > 2 {
			h.Write([]byte("tools:"))
			if len(rawTools) <= maxPromptScanItemSample {
				h.Write(compactOrRawJSON(rawTools))
			} else {
				h.Write([]byte(bodyDigestSeed(rawTools)))
			}
			h.Write([]byte{0})
		}
	}

	hasAnchor := false
	writeSegment := func(tag, val string) {
		h.Write([]byte(tag))
		if len(val) > maxPromptScanItemSample {
			val = val[:maxPromptScanItemSample]
		}
		h.Write([]byte(val))
		h.Write([]byte{0})
		hasAnchor = true
	}

	if instr := root.Get("instructions"); instr.Type == gjson.String {
		if trimmed := strings.TrimSpace(instr.Str); trimmed != "" {
			writeSegment("instr:", instr.Str)
		}
	}

	inspectItem := func(item gjson.Result) (stop bool) {
		if !item.IsObject() {
			return true
		}
		typ := item.Get("type").Str
		if typ == "additional_tools" || typ == "configuration_update" {
			return false
		}
		if typ != "" && typ != "message" {
			return true
		}
		switch item.Get("role").Str {
		case "developer", "system":
			writeSegment("dev:", anchorMessageContent(body, item.Get("content")))
			return false
		case "user":
			contentStr := anchorMessageContent(body, item.Get("content"))
			if isSyntheticUserContextText(contentStr) {
				return false
			}
			writeSegment("user:", contentStr)
			return true
		default:
			return true
		}
	}

	in := root.Get("input")
	switch {
	case in.Type == gjson.String:
		if len(in.Raw) <= maxPromptScanItemSample {
			if trimmed := strings.TrimSpace(in.Str); trimmed != "" && !isSyntheticUserContextText(trimmed) {
				writeSegment("user:", in.Str)
			}
		} else {
			writeSegment("user_raw:", in.Raw[:maxPromptScanItemSample])
		}
	case in.IsObject():
		inspectItem(in)
	case in.IsArray():
		in.ForEach(func(_, item gjson.Result) bool {
			return !inspectItem(item)
		})
	}

	if !hasAnchor {
		return ""
	}
	sum := h.Sum(nil)
	return "anchor:" + hex.EncodeToString(sum[:16])
}

func anchorMessageContent(body []byte, content gjson.Result) string {
	if txt := sampleMessageText(content); txt != "" {
		return txt
	}
	if !content.Exists() || content.Type == gjson.Null {
		return ""
	}
	return "raw:" + bodyDigestSeed(sliceOfResult(body, content))
}

func saltedEntityOrEmpty(salt string, apiKeyID int64, raw string, nowMs int64) string {
	if raw == "" {
		return ""
	}
	return saltedEntityUUIDv7(salt, apiKeyID, raw, 0, nowMs)
}

func statelessTurnTimestamps(turnStartedMs, nowMs int64) (thrTs, ctxTs, turnTs int64) {
	refStartMs := nowMs
	if turnStartedMs >= minPlausibleUUIDv7Ms {
		refStartMs = turnStartedMs
	}
	if refStartMs < minPlausibleUUIDv7Ms {
		return 0, 0, 0
	}
	return refStartMs - 9, refStartMs - 4, refStartMs - 1
}

func deriveThreadAndSessionIDs(
	salt string,
	apiKeyID int64,
	in rawTurnInputs,
	turnSeed, saltedParentThread string,
	statelessThrTs, nowMs int64,
) (threadID, sessionID, sessPrefix, rawClientThr string, sessIsPrefixed bool) {
	sessPrefix, sessRHS, sessIsPrefixed := splitPrefixedSessionKey(in.clientSess)

	convFallback := "body:" + turnSeed
	convExplicitTs := statelessThrTs
	if in.clientPCK != "" {
		convFallback = "pck:" + in.clientPCK
		convExplicitTs = 0
	} else if in.anchorSeed != "" {
		convFallback = in.anchorSeed
		convExplicitTs = 0
	}

	switch {
	case in.clientThr != "":
		threadID = saltedEntityUUIDv7(salt, apiKeyID, in.clientThr, 0, nowMs)
	case in.clientSess != "" && !sessIsPrefixed:
		// In official root sessions (`recorder.rs:221`), `session_id == thread_id`.
		threadID = saltedEntityUUIDv7(salt, apiKeyID, in.clientSess, 0, nowMs)
	default:
		threadID = saltedEntityUUIDv7(salt, apiKeyID, convFallback, convExplicitTs, nowMs)
	}

	// JSON `session_id` (`client_metadata.session_id` and `x-codex-turn-metadata.session_id`)
	// is always a bare UUID: subagents without `session_id` inherit `saltedParentThread`;
	// prefixed internal keys strip `{prefix}:` for JSON while keeping the prefix on headers/PCK.
	switch {
	case in.clientSess != "" && sessIsPrefixed:
		sessionID = saltedEntityUUIDv7(salt, apiKeyID, sessRHS, 0, nowMs)
	case in.clientSess != "":
		sessionID = saltedEntityUUIDv7(salt, apiKeyID, in.clientSess, 0, nowMs)
	case saltedParentThread != "":
		sessionID = saltedParentThread
	default:
		sessionID = threadID
	}

	rawClientThr = in.clientThr
	if rawClientThr == "" && !sessIsPrefixed {
		rawClientThr = in.clientSess
	}
	return threadID, sessionID, sessPrefix, rawClientThr, sessIsPrefixed
}

func deriveWindowAndContextIDs(
	salt string,
	apiKeyID int64,
	in rawTurnInputs,
	threadID string,
	statelessCtxTs, turnTsMs, nowMs int64,
) (winNum int, winID, ctxWinID string) {
	if n, ok := parseClientWindowSuffix(in.clientWin); ok {
		winNum = n
	} else if in.hasTMWindowNum {
		winNum = in.tmWindowNum
	}
	winID = threadID + ":" + strconv.Itoa(winNum)
	if in.clientCtxWin != "" {
		return winNum, winID, saltedEntityUUIDv7(salt, apiKeyID, in.clientCtxWin, 0, nowMs)
	}

	var threadTsMs int64
	if parsedThr, ver, ok := parseUUIDBytes(threadID); ok && ver == 7 {
		threadTsMs = extractUUIDv7TimestampMs(parsedThr)
	}
	ctxExplicitTs := int64(0)
	if in.clientThr == "" && in.clientSess == "" && in.clientPCK == "" && in.anchorSeed == "" {
		ctxExplicitTs = statelessCtxTs
	}
	if threadTsMs >= minPlausibleUUIDv7Ms && ctxExplicitTs < threadTsMs {
		ctxExplicitTs = threadTsMs + int64(winNum)*1000
		if turnTsMs > threadTsMs && ctxExplicitTs >= turnTsMs {
			ctxExplicitTs = threadTsMs
		}
	}
	return winNum, winID, saltedEntityUUIDv7(salt, apiKeyID, "ctxwin:"+winID, ctxExplicitTs, nowMs)
}

func derivePromptCacheAndHeaderSession(
	salt string,
	apiKeyID int64,
	in rawTurnInputs,
	sessionID, sessPrefix string,
	sessIsPrefixed bool,
	nowMs int64,
) (effSessionPrefix, promptCacheKey, headerSessionID string) {
	effSessionPrefix = sessPrefix
	promptCacheKey = sessionID
	headerSessionID = sessionID
	if sessIsPrefixed && in.clientPCK == "" {
		promptCacheKey = sessPrefix + ":" + sessionID
		headerSessionID = promptCacheKey
	}
	if in.clientPCK == "" {
		return effSessionPrefix, promptCacheKey, headerSessionID
	}
	if pfx, _, isPrefixed := splitPrefixedSessionKey(in.clientPCK); isPrefixed {
		effSessionPrefix = pfx
		promptCacheKey = saltSessionOrPrefixedID(salt, apiKeyID, in.clientPCK, 0, nowMs)
		if in.subagent == "" || pfx == in.subagent || in.clientSess == "" || in.clientSess == in.clientPCK {
			headerSessionID = promptCacheKey
		}
		return effSessionPrefix, promptCacheKey, headerSessionID
	}
	if in.clientSess != "" && in.clientPCK != in.clientSess {
		promptCacheKey = saltSessionOrPrefixedID(salt, apiKeyID, in.clientPCK, 0, nowMs)
	}
	return effSessionPrefix, promptCacheKey, headerSessionID
}

// deriveTurnIdentityFull derives all request UUIDs by salt-hashing any client-supplied
// IDs (`client_metadata`, inner `x-codex-turn-metadata`, `prompt_cache_key`, or
// inbound Codex HTTP headers) under the account's fixed salt in a single unified
// entity namespace while preserving UUIDv7 timestamp ordering and falling back cleanly
// for generic clients.
func deriveTurnIdentityFull(
	accountID, apiKeyID int64,
	customInstallID string,
	inboundHeaders map[string]string,
	body []byte,
	nowMs int64,
) turnIdentity {
	salt, baseInstID := accountFixedSalt(accountID, customInstallID)
	turnSeed := bodyDigestSeed(body)
	in := extractRawTurnInputs(body, inboundHeaders)

	// Always fix `installation_id` to the account's own persisted/derived value.
	instID := baseInstID

	saltedParentThread := saltedEntityOrEmpty(salt, apiKeyID, in.rawParentThread, nowMs)
	saltedParentTurn := saltedEntityOrEmpty(salt, apiKeyID, in.rawParentTurn, nowMs)
	saltedRootTurn := saltedEntityOrEmpty(salt, apiKeyID, in.rawRootTurn, nowMs)

	statelessThrTs, statelessCtxTs, statelessTurnTs := statelessTurnTimestamps(in.turnStartedMs, nowMs)
	threadID, sessionID, sessPrefix, rawClientThr, sessIsPrefixed := deriveThreadAndSessionIDs(
		salt, apiKeyID, in, turnSeed, saltedParentThread, statelessThrTs, nowMs,
	)

	var winNum int
	if n, ok := parseClientWindowSuffix(in.clientWin); ok {
		winNum = n
	} else if in.hasTMWindowNum {
		winNum = in.tmWindowNum
	}

	var turnID string
	switch {
	case in.clientTurn != "":
		turnID = saltedEntityUUIDv7(salt, apiKeyID, in.clientTurn, 0, nowMs)
	case in.activeTurnSeed != "":
		turnExplicitTs := statelessTurnTs
		if in.turnStartedMs < minPlausibleUUIDv7Ms {
			if parsedThr, ver, ok := parseUUIDBytes(threadID); ok && ver == 7 {
				if thrTs := extractUUIDv7TimestampMs(parsedThr); thrTs >= minPlausibleUUIDv7Ms {
					turnExplicitTs = thrTs + int64(winNum)*1000 + 100 + int64(in.activeTurnIdx)*1000
				}
			}
		}
		turnID = saltedEntityUUIDv7(salt, apiKeyID, "turn:"+threadID+":"+in.activeTurnSeed, turnExplicitTs, nowMs)
	default:
		turnID = saltedEntityUUIDv7(salt, apiKeyID, "turn:"+turnSeed, statelessTurnTs, nowMs)
	}
	if saltedRootTurn == "" && saltedParentThread == "" && saltedParentTurn == "" && in.subagent == "" {
		saltedRootTurn = turnID
	}
	var turnTsMs int64
	if parsedTurn, ver, ok := parseUUIDBytes(turnID); ok && ver == 7 {
		turnTsMs = extractUUIDv7TimestampMs(parsedTurn)
	}

	winNum, winID, ctxWinID := deriveWindowAndContextIDs(
		salt, apiKeyID, in, threadID, statelessCtxTs, turnTsMs, nowMs,
	)
	effSessionPrefix, promptCacheKey, headerSessionID := derivePromptCacheAndHeaderSession(
		salt, apiKeyID, in, sessionID, sessPrefix, sessIsPrefixed, nowMs,
	)

	return turnIdentity{
		Salt:               salt,
		ApiKeyID:           apiKeyID,
		NowMs:              nowMs,
		TurnTimestampMs:    turnTsMs,
		RawClientThreadID:  rawClientThr,
		SessionPrefix:      effSessionPrefix,
		InstallationID:     instID,
		SessionID:          sessionID,
		HeaderSessionID:    headerSessionID,
		ThreadID:           threadID,
		TurnID:             turnID,
		SaltedParentThread: saltedParentThread,
		SaltedParentTurn:   saltedParentTurn,
		SaltedRootTurn:     saltedRootTurn,
		Subagent:           in.subagent,
		WindowNumber:       winNum,
		WindowID:           winID,
		ContextWindowID:    ctxWinID,
		PromptCacheKey:     promptCacheKey,
	}
}

func bodyDigestSeed(body []byte) string {
	h := sha256.New()
	var lenBuf [24]byte
	h.Write(strconv.AppendInt(lenBuf[:0], int64(len(body)), 10))
	h.Write([]byte{':'})
	sample := body
	if len(sample) > bodyHashSampleBytes {
		sample = sample[:bodyHashSampleBytes]
	}
	h.Write(sample)
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

func hashedUUID(seed string, versionNibble byte) string {
	sum := sha256.Sum256([]byte(seed))
	sum[6] = (sum[6] & 0x0f) | versionNibble
	sum[8] = (sum[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func marshalJSONNoEscape(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
}

// WebSocket-only client_metadata keys (codex-rs core/src/client.rs,
// codex-api/src/common.rs).
const (
	wsResponsesLiteKey      = "ws_request_header_x_openai_internal_codex_responses_lite"
	wsStreamRequestStartKey = "x-codex-ws-stream-request-start-ms"
)

// clientMetadataInsertOrder is the order the Codex CLI inserts the
// client_metadata keys (codex-rs core/src/responses_metadata.rs
// client_metadata, then build_ws_client_metadata, set_guardian_metadata and
// stamp_ws_stream_request_start_ms).
var clientMetadataInsertOrder = []string{
	"x-codex-installation-id",
	"session_id",
	"thread_id",
	"x-codex-window-id",
	"turn_id",
	"x-openai-subagent",
	"x-codex-parent-thread-id",
	"parent_turn_id",
	"root_turn_id",
	"x-codex-turn-metadata",
	wsResponsesLiteKey,
	"guardian_credits_requested",
	wsStreamRequestStartKey,
}

// marshalClientMetadata encodes client_metadata in the CLI's insertion order
// (other keys after, sorted), not Go's sorted map order. On the wire the CLI's
// `HashMap<String, String>` has a random order (a fresh RandomState per
// map); a plugin build must be deterministic (conformance: the same input
// builds the same request), so sub2api-codex-cli re-serializes it with a
// Rust HashMap right before sending (HTTP and WebSocket).
func marshalClientMetadata(cm map[string]string) []byte {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	write := func(k string) {
		v, ok := cm[k]
		if !ok {
			return
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		buf.Write(marshalJSONNoEscape(k))
		buf.WriteByte(':')
		buf.Write(marshalJSONNoEscape(v))
	}
	for _, k := range clientMetadataInsertOrder {
		write(k)
	}
	rest := make([]string, 0, len(cm))
	for k := range cm {
		if !slices.Contains(clientMetadataInsertOrder, k) {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	for _, k := range rest {
		write(k)
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

// explicitResponsesLite reports whether the downstream client set
// responses-lite to value ("true" or "false"): in the header, in
// client_metadata under the header's name, or under the WebSocket key the
// Codex CLI sends it as (wsResponsesLiteKey; design §3.2: a value the
// client gave is respected).
func explicitResponsesLite(extra, inboundHeaders map[string]string, value string) bool {
	return strings.EqualFold(strings.TrimSpace(extra["x-openai-internal-codex-responses-lite"]), value) ||
		strings.EqualFold(strings.TrimSpace(extra[wsResponsesLiteKey]), value) ||
		strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-internal-codex-responses-lite"), value)
}

// mergedMetadata holds the header and body metadata produced by merging any
// client-supplied `client_metadata` (and inner `x-codex-turn-metadata`) with
// the account's salted turn identity and timestamps.
type mergedMetadata struct {
	HeaderTurnMeta string
	ClientMetaJSON []byte
	Subagent       string
	ParentThreadID string
	TurnState      string
	ResponsesLite  bool
	MemgenRequest  bool
}

func mergeClientMetadata(
	existing gjson.Result,
	inboundHeaders map[string]string,
	ids turnIdentity,
	model, reasoningEffort string,
	inferredLite bool,
	nowMs int64,
	ws, prewarm bool,
) mergedMetadata {
	extra := make(map[string]string)
	var rawTurnMeta string
	if existing.IsObject() {
		existing.ForEach(func(k, v gjson.Result) bool {
			key := strings.TrimSpace(k.Str)
			if key == "" || v.Type != gjson.String {
				return true
			}
			switch key {
			case "x-codex-installation-id", "session_id", "thread_id", "turn_id", "x-codex-window-id",
				"x-codex-parent-thread-id", "parent_turn_id", "root_turn_id":
				// Replaced with account-salted `ids`.
			case "x-codex-turn-metadata":
				rawTurnMeta = v.Str
			default:
				extra[key] = v.Str
			}
			return true
		})
	}
	fromHeader := strings.TrimSpace(rawTurnMeta) == ""
	if fromHeader {
		rawTurnMeta = inboundHeader(inboundHeaders, "x-codex-turn-metadata")
	}

	var tmMap map[string]any
	if trimmed := strings.TrimSpace(rawTurnMeta); trimmed != "" && gjson.Valid(trimmed) {
		_ = json.Unmarshal([]byte(trimmed), &tmMap)
	}
	if fromHeader && !prewarm && tmMap != nil {
		if rk, _ := tmMap["request_kind"].(string); strings.EqualFold(strings.TrimSpace(rk), "prewarm") {
			// A turn on a socket the prewarm opened: the upgrade's kind is
			// not the turn's.
			delete(tmMap, "request_kind")
		}
	}

	subagent := firstNonEmpty(ids.Subagent, extra["x-openai-subagent"], inboundHeader(inboundHeaders, "x-openai-subagent"))
	isMemKind := false
	if tmMap != nil {
		if rk, _ := tmMap["request_kind"].(string); strings.EqualFold(strings.TrimSpace(rk), "memory") {
			isMemKind = true
		}
	}
	effRootTurn := ids.SaltedRootTurn
	if (isMemKind && ids.SaltedParentTurn == "") || prewarm {
		// A prewarm (WebSocket generate:false) is sent before the turn
		// starts, so the official client has no root turn yet (golden
		// codex-tui/ws-direct: no root_turn_id in its client_metadata or
		// turn metadata).
		effRootTurn = ""
	}

	headerTurnMeta, bodyTurnMeta := mergeTurnMetadataMap(
		tmMap,
		ids,
		ids.SaltedParentThread,
		ids.SaltedParentTurn,
		effRootTurn,
		subagent,
		model,
		reasoningEffort,
		nowMs,
		prewarm,
	)

	if ws && !prewarm {
		if hm := prewarmHandshakeTurnMetadata(inboundHeaders); hm != nil {
			// The downstream's startup prewarm opened this socket and a turn
			// claimed it before the empty warmup was sent (codex-rs 0.178.0,
			// PR #67074): the upgrade carries the prewarm's metadata, the
			// first frame the turn's.
			headerTurnMeta, _ = mergeTurnMetadataMap(hm, ids, ids.SaltedParentThread, ids.SaltedParentTurn, "",
				subagent, model, reasoningEffort, nowMs, true)
		}
	}

	// Read `x-codex-turn-state` strictly from `inboundHeaders`, which the core's
	// cross-turn `accountBoundHeaders` tracker validates against `account.id` and
	// strips on any other account (never from `body.client_metadata`).
	turnState := inboundHeader(inboundHeaders, "x-codex-turn-state")
	explicitLiteOff := explicitResponsesLite(extra, inboundHeaders, "false")
	responsesLite := !explicitLiteOff && (inferredLite || explicitResponsesLite(extra, inboundHeaders, "true"))
	memgenRequest := ids.SessionPrefix == "memory_consolidation" ||
		strings.EqualFold(subagent, "memory_consolidation") ||
		strings.EqualFold(strings.TrimSpace(extra["x-openai-memgen-request"]), "true") ||
		strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-memgen-request"), "true")

	// Emit strictly the known official `CodexResponsesMetadata::client_metadata()`
	// keys (`responses_metadata.rs:361-398`); never forward arbitrary client keys
	// or header-only tokens (`x-codex-turn-state`, `x-openai-internal-codex-responses-lite`,
	// `x-openai-memgen-request`, `traceparent`, `tracestate`, `ws_request_header_*`).
	turnID := ids.TurnID
	if prewarm {
		// The prewarm runs before any turn: codex-rs sends an empty turn_id
		// (golden codex-tui/ws-direct).
		turnID = ""
	}
	cm := map[string]string{
		"x-codex-installation-id": ids.InstallationID,
		"session_id":              ids.SessionID,
		"thread_id":               ids.ThreadID,
		"turn_id":                 turnID,
		"x-codex-window-id":       ids.WindowID,
		"x-codex-turn-metadata":   bodyTurnMeta,
	}
	if subagent != "" {
		cm["x-openai-subagent"] = subagent
	}
	if gcr := strings.TrimSpace(extra["guardian_credits_requested"]); gcr != "" {
		cm["guardian_credits_requested"] = gcr
	} else if !strings.EqualFold(subagent, "guardian") {
		cm["guardian_credits_requested"] = "true"
	}
	if ids.SaltedParentThread != "" {
		cm["x-codex-parent-thread-id"] = ids.SaltedParentThread
	}
	if ids.SaltedParentTurn != "" {
		cm["parent_turn_id"] = ids.SaltedParentTurn
	}
	if effRootTurn != "" {
		cm["root_turn_id"] = effRootTurn
	}
	if ws {
		// WebSocket only (codex-rs core/src/client.rs build_ws_client_metadata
		// and stamp_ws_stream_request_start_ms): responses-lite rides in
		// client_metadata instead of a header, and the send time is stamped
		// last (the helper stamps it again right before writing upstream).
		// x-codex-turn-state is the helper's, per upstream connection.
		if responsesLite {
			cm[wsResponsesLiteKey] = "true"
		}
		if nowMs > 0 {
			cm[wsStreamRequestStartKey] = strconv.FormatInt(nowMs, 10)
		}
	}

	return mergedMetadata{
		HeaderTurnMeta: headerTurnMeta,
		ClientMetaJSON: marshalClientMetadata(cm),
		Subagent:       subagent,
		ParentThreadID: ids.SaltedParentThread,
		TurnState:      turnState,
		ResponsesLite:  responsesLite,
		MemgenRequest:  memgenRequest,
	}
}

// prewarmHandshakeTurnMetadata returns the downstream WebSocket upgrade's
// x-codex-turn-metadata (inboundHeaders are the upgrade request's) when its
// request_kind is "prewarm", nil otherwise.
func prewarmHandshakeTurnMetadata(inboundHeaders map[string]string) map[string]any {
	raw := inboundHeader(inboundHeaders, "x-codex-turn-metadata")
	if raw == "" || !gjson.Valid(raw) || !strings.EqualFold(strings.TrimSpace(gjson.Get(raw, "request_kind").Str), "prewarm") {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	return m
}

func mergeTurnMetadataMap(
	m map[string]any,
	ids turnIdentity,
	saltedParentThread, saltedParentTurn, saltedRootTurn string,
	subagent, model, reasoningEffort string,
	nowMs int64,
	prewarm bool,
) (headerJSON, bodyJSON string) {
	if m == nil {
		m = make(map[string]any, 16)
	} else {
		// Drop client `workspaces` (local paths, git remotes, commit hashes) and
		// any unknown client keys so failover across accounts cannot correlate them.
		for k := range m {
			if !knownTurnMetadataKeys[k] {
				delete(m, k)
			}
		}
	}

	reqKind, _ := m["request_kind"].(string)
	reqKind = strings.TrimSpace(reqKind)
	if prewarm {
		// codex-rs CodexResponsesRequestKind::Prewarm: the WebSocket
		// generate:false request at session start. Its metadata is the
		// session's before any turn: no root turn, trigger, start time or
		// workspace kind (those are set when the turn starts).
		reqKind = "prewarm"
		m["request_kind"] = reqKind
		for _, k := range []string{"root_turn_id", "turn_trigger", "turn_started_at_unix_ms", "workspace_kind"} {
			delete(m, k)
		}
	}
	if reqKind == "" {
		reqKind = "turn"
		m["request_kind"] = reqKind
	}
	isMemoryKind := strings.EqualFold(reqKind, "memory")

	// Per `CodexTurnMetadataPayload` (`responses_metadata.rs:436-455`), `request_kind == "memory"`
	// omits thread/window/installation identity unless explicitly present.
	if !isMemoryKind {
		m["installation_id"] = ids.InstallationID
		m["session_id"] = ids.SessionID
		m["thread_id"] = ids.ThreadID
		m["window_id"] = ids.WindowID
		m["window_number"] = ids.WindowNumber
		m["context_window_id"] = ids.ContextWindowID
	} else {
		if _, ok := m["installation_id"]; ok {
			m["installation_id"] = ids.InstallationID
		}
		if _, ok := m["session_id"]; ok {
			m["session_id"] = ids.SessionID
		}
		if _, ok := m["thread_id"]; ok {
			m["thread_id"] = ids.ThreadID
		}
		if _, ok := m["window_id"]; ok {
			m["window_id"] = ids.WindowID
		}
		if _, ok := m["context_window_id"]; ok {
			m["context_window_id"] = ids.ContextWindowID
		}
	}
	m["turn_id"] = ids.TurnID
	if prewarm {
		m["turn_id"] = ""
	}

	// Per `turn_metadata.rs:498-500`, `parent_thread_id` clears `forked_from_thread_id`.
	if saltedParentThread != "" {
		m["parent_thread_id"] = saltedParentThread
		delete(m, "forked_from_thread_id")
	} else if f, ok := m["forked_from_thread_id"].(string); ok && strings.TrimSpace(f) != "" {
		m["forked_from_thread_id"] = saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, f, 0, nowMs)
	}
	if saltedParentTurn != "" {
		m["parent_turn_id"] = saltedParentTurn
	}
	if saltedRootTurn != "" {
		m["root_turn_id"] = saltedRootTurn
	}

	// Honor valid client `turn_started_at_unix_ms` when present; stamp current clock otherwise.
	if !prewarm && !hasValidTurnStartMs(m["turn_started_at_unix_ms"]) {
		delete(m, "turn_started_at_unix_ms")
		if nowMs > 0 {
			m["turn_started_at_unix_ms"] = nowMs
		}
	}
	effSandbox := ids.effectiveSandbox()
	existingSB, _ := m["sandbox"].(string)
	finalSandbox := alignTurnSandbox(existingSB, ids)
	m["sandbox"] = finalSandbox

	isTurnKind := strings.EqualFold(reqKind, "turn")
	// A prewarm carries the same session fields as a turn (golden
	// codex-tui/ws-direct), only not the turn-scoped ones.
	if isTurnKind || prewarm {
		if sm, ok := m["sandbox_mode"].(string); !ok || strings.TrimSpace(sm) == "" {
			if finalSandbox == "none" {
				m["sandbox_mode"] = "danger-full-access"
			} else {
				m["sandbox_mode"] = "workspace-write"
			}
		}
		if hi, ok := m["history_initialization"].(string); !ok || strings.TrimSpace(hi) == "" {
			m["history_initialization"] = "new"
		}
		if ts, ok := m["thread_source"].(string); !ok || strings.TrimSpace(ts) == "" {
			if subagent != "" || saltedParentThread != "" {
				m["thread_source"] = "subagent"
			} else {
				m["thread_source"] = "user"
			}
		}
		// turn_trigger: the TUI sets "user" on composer prompts and a child
		// thread inherits its parent's (codex-rs tui/src/app_server_session.rs,
		// core/src/thread_spawn.rs); helper threads (thread_source a feature
		// such as "thread_title", or guardian_review) send none.
		ts, _ := m["thread_source"].(string)
		if tt, ok := m["turn_trigger"].(string); !prewarm && (!ok || strings.TrimSpace(tt) == "") {
			switch {
			case strings.EqualFold(subagent, "memory_consolidation"):
				m["turn_trigger"] = "memory_consolidation"
			case ts == "user" || ts == "subagent":
				m["turn_trigger"] = "user"
			}
		}
		// workspace_kind: the app server adds it for codex-tui composer
		// prompts only (app-server turn_processor.rs: client codex-tui and
		// a client_user_message_id), "projectless" unless the thread was
		// assigned a project.
		if _, ok := m["workspace_kind"]; !ok && !prewarm && ts == "user" && m["turn_trigger"] == "user" &&
			subagent == "" && saltedParentThread == "" {
			m["workspace_kind"] = "projectless"
		}
		if _, ok := m["analytics_enabled"]; !ok {
			m["analytics_enabled"] = true
		}
	}
	if _, ok := m["agent_name"]; !ok && !isMemoryKind && subagent == "" && saltedParentThread == "" {
		m["agent_name"] = "/root"
	}
	if _, ok := m["auto_review_enabled"]; !ok && !isMemoryKind {
		m["auto_review_enabled"] = false
	}
	if _, ok := m["node_repl_auto_review_required"]; !ok && !isMemoryKind {
		m["node_repl_auto_review_required"] = modelProfileFor(model).nodeReplAutoReviewRequired
	}
	if _, ok := m["node_repl_disabled"]; !ok && !isMemoryKind {
		m["node_repl_disabled"] = false
	}
	if model != "" {
		m["model"] = model
	}
	if reasoningEffort != "" {
		m["reasoning_effort"] = reasoningEffort
	}

	bodyJSON = fitTurnMetadataASCII(m, true, effSandbox)
	headerJSON = fitTurnMetadataASCII(m, false, effSandbox)
	return headerJSON, bodyJSON
}

func hasValidTurnStartMs(v any) bool {
	switch n := v.(type) {
	case int64:
		return n >= minPlausibleUUIDv7Ms
	case float64:
		return n >= float64(minPlausibleUUIDv7Ms) && n < 1e16
	case json.Number:
		i, err := n.Int64()
		return err == nil && i >= minPlausibleUUIDv7Ms
	default:
		return false
	}
}

func fitTurnMetadataASCII(src map[string]any, includeToolNamespaces bool, fallbackSandbox string) string {
	cp := make(map[string]any, len(src))
	for k, v := range src {
		if !includeToolNamespaces && k == "tool_namespaces_info" {
			continue
		}
		cp[k] = v
	}
	encode := func() string {
		return toASCIIJSON(marshalTurnMetadata(cp))
	}
	ascii := encode()
	if len(ascii) <= maxTurnMetadataBytes {
		return ascii
	}

	// Progressively drop optional bulky fields if still above 8096 bytes.
	for _, dropKey := range []string{"tool_namespaces_info", "model", "reasoning_effort"} {
		if len(ascii) <= maxTurnMetadataBytes {
			break
		}
		delete(cp, dropKey)
		ascii = encode()
	}
	if len(ascii) <= maxTurnMetadataBytes {
		return ascii
	}

	// Final guarantee that header/metadata never exceeds 8096 bytes while preserving
	// sandbox, request_kind, window_number, and non-nil core IDs.
	sb, _ := cp["sandbox"].(string)
	if strings.TrimSpace(sb) == "" {
		sb = fallbackSandbox
	}
	if sb == "" {
		sb = hostSandbox()
	}
	reqKind, _ := cp["request_kind"].(string)
	if strings.TrimSpace(reqKind) == "" {
		reqKind = "turn"
	}
	minimal := map[string]any{
		"turn_id":      cp["turn_id"],
		"request_kind": reqKind,
		"sandbox":      sb,
	}
	for _, key := range []string{"installation_id", "session_id", "thread_id", "window_id", "window_number", "context_window_id"} {
		if v, ok := cp[key]; ok && v != nil {
			minimal[key] = v
		}
	}
	return toASCIIJSON(marshalTurnMetadata(minimal))
}

// turnMetadataFieldOrder is the declaration order of codex-rs
// `CodexTurnMetadataPayload` (core/src/responses_metadata.rs), which serde
// serializes in order; its flattened `extra` (a BTreeMap, so sorted) comes
// after, which is where the remaining known keys (`model`,
// `reasoning_effort`, `workspace_kind`) go.
var turnMetadataFieldOrder = []string{
	"guardian_recorded_items",
	"installation_id",
	"session_id",
	"thread_id",
	"agent_name",
	"turn_id",
	"window_id",
	"window_number",
	"context_window_id",
	"request_kind",
	"history_initialization",
	"forked_from_thread_id",
	"forked_from_ordinal_exclusive",
	"parent_thread_id",
	"parent_turn_id",
	"root_turn_id",
	"subagent_kind",
	"thread_source",
	"turn_trigger",
	"sandbox",
	"sandbox_mode",
	"auto_review_enabled",
	"node_repl_auto_review_required",
	"node_repl_disabled",
	"workspaces",
	"tool_namespaces_info",
	"turn_started_at_unix_ms",
	"history_ingest_requested",
	"analytics_enabled",
	"compaction",
}

var turnMetadataFieldRank = func() map[string]bool {
	m := make(map[string]bool, len(turnMetadataFieldOrder))
	for _, k := range turnMetadataFieldOrder {
		m[k] = true
	}
	return m
}()

// marshalTurnMetadata encodes x-codex-turn-metadata in the official field
// order (turnMetadataFieldOrder, then the other keys sorted). Null values are
// left out like serde's skip_serializing_if = "Option::is_none".
func marshalTurnMetadata(m map[string]any) []byte {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	write := func(k string) {
		v, ok := m[k]
		if !ok || v == nil {
			return
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		buf.Write(marshalJSONNoEscape(k))
		buf.WriteByte(':')
		buf.Write(marshalJSONNoEscape(v))
	}
	for _, k := range turnMetadataFieldOrder {
		write(k)
	}
	extra := make([]string, 0, len(m))
	for k := range m {
		if !turnMetadataFieldRank[k] {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	for _, k := range extra {
		write(k)
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

// routingHint formats `x-codex-routing-hint` matching
// `ModelClient::build_routing_hint_header` in `codex-rs/core/src/client.rs`.
func routingHint(model, serviceTier string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	tier := strings.TrimSpace(serviceTier)
	if tier != "" {
		return "model=" + model + ";tier=" + tier
	}
	return "model=" + model
}

// toASCIIJSON escapes any non-ASCII rune (> 0x7f) as `\uXXXX` (or UTF-16
// surrogate pairs), matching `codex_utils_string::to_ascii_json_string`.
func toASCIIJSON(b []byte) string {
	hasNonASCII := false
	for _, c := range b {
		if c >= 0x80 {
			hasNonASCII = true
			break
		}
	}
	if !hasNonASCII {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b) + 16)
	for _, r := range string(b) {
		if r < 0x80 {
			sb.WriteByte(byte(r))
			continue
		}
		if r <= 0xFFFF {
			fmt.Fprintf(&sb, `\u%04x`, r)
			continue
		}
		r1, r2 := utf16.EncodeRune(r)
		fmt.Fprintf(&sb, `\u%04x\u%04x`, r1, r2)
	}
	return sb.String()
}
