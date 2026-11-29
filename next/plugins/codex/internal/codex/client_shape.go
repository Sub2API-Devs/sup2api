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
	"runtime"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
)

// Official Codex CLI wire constants (`openai/codex`, `codex-rs` 0.172.0):
//
//   - login/src/auth/default_client.rs: DEFAULT_ORIGINATOR = "codex_cli_rs",
//     User-Agent "{originator}/{version} ({os_type} {os_version}; {arch}) {term}"
//   - model-provider-info/src/lib.rs: version = CARGO_PKG_VERSION ("0.172.0")
//   - core/src/client.rs & codex-api/src/requests/headers.rs: session-id,
//     thread-id, x-client-request-id, x-codex-window-id, x-codex-turn-metadata,
//     x-codex-beta-features, x-codex-routing-hint, x-codex-exclude,
//     x-codex-exclude-stream-fields
//   - core/src/responses_metadata.rs & turn_metadata.rs: client_metadata and
//     ASCII-escaped x-codex-turn-metadata JSON (<= 8096 bytes).

const (
	// OfficialOriginator is `DEFAULT_ORIGINATOR` in `codex-rs`.
	OfficialOriginator = "codex_cli_rs"
	// OfficialVersion is `CARGO_PKG_VERSION` of `codex-rs` (`0.172.0`).
	OfficialVersion = "0.172.0"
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
	"elementary", "raspbian", "wolfi", "void",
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
	"sandbox":                        true,
	"auto_review_enabled":            true,
	"node_repl_auto_review_required": true,
	"node_repl_disabled":             true,
	"turn_started_at_unix_ms":        true,
	"model":                          true,
	"reasoning_effort":               true,
	"agent_name":                     true,
	"sandbox_mode":                   true,
	"codex_version":                  true,
	"workspaces":                     true,
	"tool_namespaces_info":           true,
}

// defaultUserAgent formats `{originator}/{version} ({os_type} {os_version}; {arch}) {terminal}`
// matching `codex-rs/login/src/auth/default_client.rs:get_codex_user_agent()` using the
// real host OS version, CPU architecture, and terminal environment (zero hardware IDs).
func defaultUserAgent() string {
	osLabel := detectHostOSLabel()
	term := detectTerminalFrom(os.LookupEnv)
	candidate := OfficialOriginator + "/" + OfficialVersion + " (" + osLabel + "; " + officialArch() + ") " + term
	return sanitizeUserAgentASCII(candidate)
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

func parseLinuxOSRelease(content string) string {
	var id, name, versionID string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val := strings.TrimSpace(strings.Trim(strings.TrimSpace(v), `"'`))
		switch strings.TrimSpace(k) {
		case "ID":
			id = strings.ToLower(val)
		case "NAME":
			name = val
		case "VERSION_ID":
			versionID = val
		}
	}
	var distro string
	switch {
	case id == "ubuntu":
		distro = "Ubuntu"
	case id == "debian":
		distro = "Debian"
	case id == "alpine":
		distro = "Alpine Linux"
	case id == "arch":
		distro = "Arch Linux"
	case id == "fedora":
		distro = "Fedora"
	case id == "centos":
		distro = "CentOS"
	case id == "rhel":
		distro = "Red Hat Enterprise Linux"
	case id == "rocky":
		distro = "Rocky Linux"
	case id == "almalinux":
		distro = "AlmaLinux"
	case id == "nixos":
		distro = "NixOS"
	case strings.HasPrefix(id, "opensuse"):
		distro = "openSUSE"
	case name != "":
		distro = strings.TrimSpace(strings.TrimSuffix(name, " GNU/Linux"))
	default:
		return ""
	}
	if versionID == "" {
		versionID = "rolling"
	}
	return distro + " " + versionID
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

// explicitSandboxForUserAgent inspects the `(<os_type> <os_version>; <arch>)`
// segment of a User-Agent string and returns the matching `codex-rs` sandbox
// identifier (`"seatbelt"` for macOS, `"windows"` for Windows, `"landlock"`
// for Linux distributions), or `""` when no recognized OS token is present.
func explicitSandboxForUserAgent(ua string) string {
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

func isOSSpecificSandbox(s string) bool {
	switch s {
	case "seatbelt", "windows", "landlock":
		return true
	default:
		return false
	}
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
	return deriveTurnIdentityFull(accountID, apiKeyID, customInstallID, nil, "", body, false, nowMs)
}

// deriveTurnIdentityFull derives all request UUIDs by salt-hashing any client-supplied
// IDs (`client_metadata`, inner `x-codex-turn-metadata`, `prompt_cache_key`, or
// inbound Codex HTTP/WS headers) under the account's fixed salt in a single unified
// entity namespace while preserving UUIDv7 timestamp ordering and falling back cleanly
// for generic clients.
func deriveTurnIdentityFull(
	accountID, apiKeyID int64,
	customInstallID string,
	inboundHeaders map[string]string,
	sessionFP string,
	body []byte,
	ws bool,
	nowMs int64,
) turnIdentity {
	salt, baseInstID := accountFixedSalt(accountID, customInstallID)
	turnSeed := bodyDigestSeed(body)

	root := gjson.ParseBytes(body)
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

	clientInst := firstNonEmpty(cm.Get("x-codex-installation-id").Str, tm.Get("installation_id").Str)
	clientThr := firstNonEmpty(cm.Get("thread_id").Str, tm.Get("thread_id").Str, hdrThr)
	bodySess := firstNonEmpty(cm.Get("session_id").Str, tm.Get("session_id").Str)
	clientSess := bodySess
	if clientSess == "" && (clientPCK == "" || hdrThr != "") {
		clientSess = hdrSess
	}
	clientTurn := firstNonEmpty(cm.Get("turn_id").Str, tm.Get("turn_id").Str)
	clientWin := firstNonEmpty(cm.Get("x-codex-window-id").Str, tm.Get("window_id").Str, inboundHeader(inboundHeaders, "x-codex-window-id"))
	clientCtxWin := strings.TrimSpace(tm.Get("context_window_id").Str)
	rawParentThread := firstNonEmpty(cm.Get("x-codex-parent-thread-id").Str, tm.Get("parent_thread_id").Str, inboundHeader(inboundHeaders, "x-codex-parent-thread-id"))
	rawParentTurn := firstNonEmpty(cm.Get("parent_turn_id").Str, tm.Get("parent_turn_id").Str)
	rawRootTurn := firstNonEmpty(cm.Get("root_turn_id").Str, tm.Get("root_turn_id").Str)
	subagent := firstNonEmpty(cm.Get("x-openai-subagent").Str, inboundHeader(inboundHeaders, "x-openai-subagent"))

	instID := baseInstID
	if clientInst != "" {
		instID = saltedUUIDv4(salt, apiKeyID, "install", clientInst)
	}

	var saltedParentThread, saltedParentTurn, saltedRootTurn string
	if rawParentThread != "" {
		saltedParentThread = saltedEntityUUIDv7(salt, apiKeyID, rawParentThread, 0, nowMs)
	}
	if rawParentTurn != "" {
		saltedParentTurn = saltedEntityUUIDv7(salt, apiKeyID, rawParentTurn, 0, nowMs)
	}
	if rawRootTurn != "" {
		saltedRootTurn = saltedEntityUUIDv7(salt, apiKeyID, rawRootTurn, 0, nowMs)
	}

	// Reference start timestamp for stateless generated UUIDv7s so `threadTs <= ctxWinTs <= turnTs < startMs`.
	refStartMs := nowMs
	if tsField := tm.Get("turn_started_at_unix_ms"); tsField.Type == gjson.Number && tsField.Int() >= minPlausibleUUIDv7Ms {
		refStartMs = tsField.Int()
	}
	var statelessThrTs, statelessCtxTs, statelessTurnTs int64
	if refStartMs >= minPlausibleUUIDv7Ms {
		statelessTurnTs = refStartMs - 1
		statelessCtxTs = refStartMs - 4
		statelessThrTs = refStartMs - 9
	}

	convFallback := "body:" + turnSeed
	convExplicitTs := statelessThrTs
	if clientPCK != "" {
		convFallback = "pck:" + clientPCK
		convExplicitTs = 0
	} else if ws && strings.TrimSpace(sessionFP) != "" {
		convFallback = "wsfp:" + strings.TrimSpace(sessionFP)
		convExplicitTs = 0
	}

	sessPrefix, sessRHS, sessIsPrefixed := splitPrefixedSessionKey(clientSess)

	var threadID string
	switch {
	case clientThr != "":
		threadID = saltedEntityUUIDv7(salt, apiKeyID, clientThr, 0, nowMs)
	case clientSess != "" && !sessIsPrefixed:
		// In official root sessions (`recorder.rs:221`), `session_id == thread_id`.
		threadID = saltedEntityUUIDv7(salt, apiKeyID, clientSess, 0, nowMs)
	default:
		threadID = saltedEntityUUIDv7(salt, apiKeyID, convFallback, convExplicitTs, nowMs)
	}

	// JSON `session_id` (`client_metadata.session_id` and `x-codex-turn-metadata.session_id`)
	// is always a bare UUID: subagents without `session_id` inherit `saltedParentThread`;
	// prefixed internal keys strip `{prefix}:` for JSON while keeping the prefix on headers/PCK.
	var sessionID string
	switch {
	case clientSess != "" && sessIsPrefixed:
		sessionID = saltedEntityUUIDv7(salt, apiKeyID, sessRHS, 0, nowMs)
	case clientSess != "":
		sessionID = saltedEntityUUIDv7(salt, apiKeyID, clientSess, 0, nowMs)
	case saltedParentThread != "":
		sessionID = saltedParentThread
	default:
		sessionID = threadID
	}

	var turnID string
	if clientTurn != "" {
		turnID = saltedEntityUUIDv7(salt, apiKeyID, clientTurn, 0, nowMs)
	} else {
		turnID = saltedEntityUUIDv7(salt, apiKeyID, "turn:"+turnSeed, statelessTurnTs, nowMs)
	}
	var turnTsMs int64
	if parsedTurn, ver, ok := parseUUIDBytes(turnID); ok && ver == 7 {
		turnTsMs = extractUUIDv7TimestampMs(parsedTurn)
	}

	winNum := 0
	if n, ok := parseClientWindowSuffix(clientWin); ok {
		winNum = n
	} else if wn := tm.Get("window_number"); wn.Type == gjson.Number && wn.Int() >= 0 {
		winNum = int(wn.Int())
	}
	winID := threadID + ":" + strconv.Itoa(winNum)

	var threadTsMs int64
	if parsedThr, ver, ok := parseUUIDBytes(threadID); ok && ver == 7 {
		threadTsMs = extractUUIDv7TimestampMs(parsedThr)
	}
	var ctxWinID string
	if clientCtxWin != "" {
		ctxWinID = saltedEntityUUIDv7(salt, apiKeyID, clientCtxWin, 0, nowMs)
	} else {
		ctxExplicitTs := int64(0)
		if clientThr == "" && clientSess == "" && clientPCK == "" && !(ws && strings.TrimSpace(sessionFP) != "") {
			ctxExplicitTs = statelessCtxTs
		}
		if threadTsMs >= minPlausibleUUIDv7Ms && ctxExplicitTs < threadTsMs {
			ctxExplicitTs = threadTsMs + int64(winNum)*1000
			if turnTsMs > threadTsMs && ctxExplicitTs >= turnTsMs {
				ctxExplicitTs = threadTsMs
			}
		}
		ctxWinID = saltedEntityUUIDv7(salt, apiKeyID, "ctxwin:"+winID, ctxExplicitTs, nowMs)
	}

	effSessionPrefix := sessPrefix
	promptCacheKey := sessionID
	headerSessionID := sessionID
	if sessIsPrefixed && clientPCK == "" {
		promptCacheKey = sessPrefix + ":" + sessionID
		headerSessionID = promptCacheKey
	}
	if clientPCK != "" {
		if pfx, _, isPrefixed := splitPrefixedSessionKey(clientPCK); isPrefixed {
			effSessionPrefix = pfx
			promptCacheKey = saltSessionOrPrefixedID(salt, apiKeyID, clientPCK, 0, nowMs)
			if subagent == "" || pfx == subagent || clientSess == "" || clientSess == clientPCK {
				headerSessionID = promptCacheKey
			}
		} else if clientSess != "" && clientPCK != clientSess {
			promptCacheKey = saltSessionOrPrefixedID(salt, apiKeyID, clientPCK, 0, nowMs)
		}
	}

	rawClientThr := clientThr
	if rawClientThr == "" && !sessIsPrefixed {
		rawClientThr = clientSess
	}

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
		Subagent:           subagent,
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
	Traceparent    string
	Tracestate     string
}

func mergeClientMetadata(
	existing gjson.Result,
	inboundHeaders map[string]string,
	ids turnIdentity,
	model, reasoningEffort string,
	inferredLite, ws bool,
	nowMs int64,
) mergedMetadata {
	extra := make(map[string]string)
	var rawTurnMeta, rawParentThread, rawParentTurn, rawRootTurn string
	if existing.IsObject() {
		existing.ForEach(func(k, v gjson.Result) bool {
			key := strings.TrimSpace(k.Str)
			if key == "" || v.Type != gjson.String {
				return true
			}
			switch key {
			case "x-codex-installation-id", "session_id", "thread_id", "turn_id", "x-codex-window-id":
				// Replaced with account-salted `ids`.
			case "x-codex-turn-metadata":
				rawTurnMeta = v.Str
			case "x-codex-parent-thread-id":
				rawParentThread = strings.TrimSpace(v.Str)
			case "parent_turn_id":
				rawParentTurn = strings.TrimSpace(v.Str)
			case "root_turn_id":
				rawRootTurn = strings.TrimSpace(v.Str)
			default:
				extra[key] = v.Str
			}
			return true
		})
	}
	if strings.TrimSpace(rawTurnMeta) == "" {
		rawTurnMeta = inboundHeader(inboundHeaders, "x-codex-turn-metadata")
	}

	var tmMap map[string]any
	if trimmed := strings.TrimSpace(rawTurnMeta); trimmed != "" && gjson.Valid(trimmed) {
		_ = json.Unmarshal([]byte(trimmed), &tmMap)
	}

	saltedParentThread := ids.SaltedParentThread
	if saltedParentThread == "" {
		if rawParentThread == "" && tmMap != nil {
			if s, ok := tmMap["parent_thread_id"].(string); ok {
				rawParentThread = strings.TrimSpace(s)
			}
		}
		if rawParentThread == "" {
			rawParentThread = inboundHeader(inboundHeaders, "x-codex-parent-thread-id")
		}
		if rawParentThread != "" {
			saltedParentThread = saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, rawParentThread, 0, nowMs)
		}
	}

	saltedParentTurn := ids.SaltedParentTurn
	if saltedParentTurn == "" {
		if rawParentTurn == "" && tmMap != nil {
			if s, ok := tmMap["parent_turn_id"].(string); ok {
				rawParentTurn = strings.TrimSpace(s)
			}
		}
		if rawParentTurn != "" {
			saltedParentTurn = saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, rawParentTurn, 0, nowMs)
		}
	}

	saltedRootTurn := ids.SaltedRootTurn
	if saltedRootTurn == "" {
		if rawRootTurn == "" && tmMap != nil {
			if s, ok := tmMap["root_turn_id"].(string); ok {
				rawRootTurn = strings.TrimSpace(s)
			}
		}
		if rawRootTurn != "" {
			saltedRootTurn = saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, rawRootTurn, 0, nowMs)
		}
	}

	headerTurnMeta, bodyTurnMeta := mergeTurnMetadataMap(
		tmMap,
		ids,
		saltedParentThread,
		saltedParentTurn,
		saltedRootTurn,
		model,
		reasoningEffort,
		nowMs,
	)

	subagent := firstNonEmpty(ids.Subagent, extra["x-openai-subagent"], inboundHeader(inboundHeaders, "x-openai-subagent"))
	turnState := firstNonEmpty(extra["x-codex-turn-state"], inboundHeader(inboundHeaders, "x-codex-turn-state"))
	responsesLite := inferredLite ||
		strings.EqualFold(strings.TrimSpace(extra["ws_request_header_x_openai_internal_codex_responses_lite"]), "true") ||
		strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-internal-codex-responses-lite"), "true")
	memgenRequest := ids.SessionPrefix == "memory_consolidation" ||
		strings.EqualFold(strings.TrimSpace(extra["ws_request_header_x_openai_memgen_request"]), "true") ||
		strings.EqualFold(strings.TrimSpace(extra["x-openai-memgen-request"]), "true") ||
		strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-memgen-request"), "true")
	traceparent := firstNonEmpty(extra["ws_request_header_traceparent"], extra["traceparent"], inboundHeader(inboundHeaders, "traceparent"))
	tracestate := firstNonEmpty(extra["ws_request_header_tracestate"], extra["tracestate"], inboundHeader(inboundHeaders, "tracestate"))

	cm := make(map[string]string, len(extra)+12)
	for k, v := range extra {
		cm[k] = v
	}
	cm["x-codex-installation-id"] = ids.InstallationID
	cm["session_id"] = ids.SessionID
	cm["thread_id"] = ids.ThreadID
	cm["turn_id"] = ids.TurnID
	cm["x-codex-window-id"] = ids.WindowID
	cm["x-codex-turn-metadata"] = bodyTurnMeta
	if subagent != "" {
		cm["x-openai-subagent"] = subagent
	}
	if !strings.EqualFold(subagent, "guardian") && strings.TrimSpace(cm["guardian_credits_requested"]) == "" {
		cm["guardian_credits_requested"] = "true"
	}
	if saltedParentThread != "" {
		cm["x-codex-parent-thread-id"] = saltedParentThread
	}
	if saltedParentTurn != "" {
		cm["parent_turn_id"] = saltedParentTurn
	}
	if saltedRootTurn != "" {
		cm["root_turn_id"] = saltedRootTurn
	}

	if ws {
		delete(cm, "traceparent")
		delete(cm, "tracestate")
		delete(cm, "x-openai-memgen-request")
		if traceparent != "" {
			cm["ws_request_header_traceparent"] = traceparent
		}
		if tracestate != "" {
			cm["ws_request_header_tracestate"] = tracestate
		}
		if responsesLite {
			cm["ws_request_header_x_openai_internal_codex_responses_lite"] = "true"
		}
		if memgenRequest {
			cm["ws_request_header_x_openai_memgen_request"] = "true"
		}
		if turnState != "" && paramoverride.ValidHeaderValue(turnState) {
			cm["x-codex-turn-state"] = turnState
		}
		if strings.TrimSpace(cm["x-codex-ws-stream-request-start-ms"]) == "" && nowMs > 0 {
			cm["x-codex-ws-stream-request-start-ms"] = strconv.FormatInt(nowMs, 10)
		}
	} else {
		// On HTTP `/responses`, `ResponsesApiRequest.client_metadata` comes from
		// `CodexResponsesMetadata::client_metadata()` (`responses_metadata.rs:361-398`),
		// which never carries WebSocket-only pseudo-header keys or `x-codex-turn-state`.
		delete(cm, "x-codex-ws-stream-request-start-ms")
		delete(cm, "x-codex-turn-state")
		delete(cm, "ws_request_header_x_openai_internal_codex_responses_lite")
		delete(cm, "ws_request_header_x_openai_memgen_request")
		delete(cm, "x-openai-memgen-request")
		delete(cm, "ws_request_header_traceparent")
		delete(cm, "ws_request_header_tracestate")
		delete(cm, "traceparent")
		delete(cm, "tracestate")
	}

	return mergedMetadata{
		HeaderTurnMeta: headerTurnMeta,
		ClientMetaJSON: marshalJSONNoEscape(cm),
		Subagent:       subagent,
		ParentThreadID: saltedParentThread,
		TurnState:      turnState,
		ResponsesLite:  responsesLite,
		MemgenRequest:  memgenRequest,
		Traceparent:    traceparent,
		Tracestate:     tracestate,
	}
}

func mergeTurnMetadataMap(
	m map[string]any,
	ids turnIdentity,
	saltedParentThread, saltedParentTurn, saltedRootTurn string,
	model, reasoningEffort string,
	nowMs int64,
) (headerJSON, bodyJSON string) {
	if m == nil {
		m = make(map[string]any, 16)
	}

	reqKind, _ := m["request_kind"].(string)
	reqKind = strings.TrimSpace(reqKind)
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
	if !hasValidTurnStartMs(m["turn_started_at_unix_ms"]) {
		delete(m, "turn_started_at_unix_ms")
		if nowMs > 0 {
			m["turn_started_at_unix_ms"] = nowMs
		}
	}
	effSandbox := ids.effectiveSandbox()
	if s, ok := m["sandbox"].(string); !ok || strings.TrimSpace(s) == "" {
		m["sandbox"] = effSandbox
	} else if trimmed := strings.TrimSpace(s); ids.ExplicitSandbox != "" && isOSSpecificSandbox(trimmed) && trimmed != ids.ExplicitSandbox {
		m["sandbox"] = ids.ExplicitSandbox
	}
	if _, ok := m["auto_review_enabled"]; !ok && !isMemoryKind {
		m["auto_review_enabled"] = false
	}
	if _, ok := m["node_repl_auto_review_required"]; !ok && !isMemoryKind {
		m["node_repl_auto_review_required"] = false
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
		return toASCIIJSON(marshalJSONNoEscape(cp))
	}
	ascii := encode()
	if len(ascii) <= maxTurnMetadataBytes {
		return ascii
	}

	// 1. Strip any unknown/custom client keys first.
	for k := range cp {
		if !knownTurnMetadataKeys[k] {
			delete(cp, k)
		}
	}
	ascii = encode()
	if len(ascii) <= maxTurnMetadataBytes {
		return ascii
	}

	// 2. Trim workspace remote URLs down to "origin" before dropping workspaces.
	if trimWorkspaceRemotesToOrigin(cp) {
		ascii = encode()
		if len(ascii) <= maxTurnMetadataBytes {
			return ascii
		}
	}

	// 3. Progressively drop optional bulky fields.
	for _, dropKey := range []string{"workspaces", "tool_namespaces_info", "model", "reasoning_effort"} {
		if len(ascii) <= maxTurnMetadataBytes {
			break
		}
		delete(cp, dropKey)
		ascii = encode()
	}
	if len(ascii) <= maxTurnMetadataBytes {
		return ascii
	}

	// 4. Final guarantee that header/metadata never exceeds 8096 bytes while preserving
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
	return toASCIIJSON(marshalJSONNoEscape(minimal))
}

func trimWorkspaceRemotesToOrigin(cp map[string]any) bool {
	wsMap, ok := cp["workspaces"].(map[string]any)
	if !ok || len(wsMap) == 0 {
		return false
	}
	trimmed := false
	newWS := make(map[string]any, len(wsMap))
	for dir, rawEntry := range wsMap {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			newWS[dir] = rawEntry
			continue
		}
		remotes, ok := entry["associated_remote_urls"].(map[string]any)
		if !ok || len(remotes) <= 1 {
			newWS[dir] = entry
			continue
		}
		entryCopy := make(map[string]any, len(entry))
		for k, v := range entry {
			entryCopy[k] = v
		}
		if origin, hasOrigin := remotes["origin"]; hasOrigin {
			entryCopy["associated_remote_urls"] = map[string]any{"origin": origin}
		} else {
			delete(entryCopy, "associated_remote_urls")
		}
		newWS[dir] = entryCopy
		trimmed = true
	}
	if trimmed {
		cp["workspaces"] = newWS
	}
	return trimmed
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
