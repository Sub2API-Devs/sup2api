// Package telemetry implements multi-node shared session/turn state,
// Cloudflare/LB cookie management, reasoning ciphertext backfill, and
// official rust-v0.179.0 client & request telemetry for the codex plugin.
package telemetry

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// DefaultOfficialVersion is CARGO_PKG_VERSION of official codex-rs rust-v0.179.0.
	DefaultOfficialVersion = "0.179.0"
	// DefaultOriginator is the interactive TUI app-server client name.
	DefaultOriginator = "codex-tui"
	// WhamOriginator is DEFAULT_ORIGINATOR in codex-rs before TUI client suffix attachment.
	WhamOriginator = "codex_cli_rs"

	DefaultColsBucket = "80-119"
	DefaultRowsBucket = "24-39"
)

// Persona describes the deterministic client device and OS profile derived from
// an account's effective User-Agent and originator, aligned with codex-rs rust-v0.179.0.
type Persona struct {
	AppVersion    string
	Originator    string
	ClientName    string
	ClientVersion string
	RPCTransport  string // "stdio" | "in_process"
	UserAgent     string
	WhamUserAgent string
	RuntimeOS     string // "linux" | "macos" | "windows"
	OtelOS        string // sanitized os_info Type preserving case, e.g. "Ubuntu", "Debian", "Mac_OS", "Windows", "Linux"
	OSVersion     string // e.g. "24.4.0", "15.3.0", "10.0.22631"
	Arch          string // "x86_64" | "aarch64" | "arm64" | "x86"
	Terminal      string // e.g. "xterm-256color", "Apple_Terminal/455", "WindowsTerminal"
	Sandbox       string // "seccomp" | "seatbelt" | "windows_sandbox"
	ColsBucket    string // "80-119"
	RowsBucket    string // "24-39"
}

// RuntimeArch returns Rust std::env::consts::ARCH for analytics-events runtime metadata
// ("aarch64" on Apple Silicon / Windows ARM where os_info reports "arm64", "x86_64" on amd64).
func (p Persona) RuntimeArch() string {
	switch p.Arch {
	case "arm64", "aarch64":
		return "aarch64"
	case "amd64", "x86_64", "":
		return "x86_64"
	default:
		return p.Arch
	}
}

// officialUARE parses "{originator}/{version} ({os}; {arch}) {terminal}" with optional " ({client}; {version})",
// including space-bearing originators such as "Codex Desktop".
var officialUARE = regexp.MustCompile(`^([^/\r\n]+)/([^\s(/]+) \(([^()]*)\) ([^\s()]+)(?: \(([^()]*)\))?$`)

var linuxDistroPrefixes = []string{
	"linux", "ubuntu", "debian", "arch", "fedora", "alpine", "rocky", "alma",
	"redhat", "red hat", "centos", "nixos", "opensuse", "suse", "manjaro",
	"mint", "pop", "kali", "gentoo", "endeavouros", "cachyos", "zorin",
	"elementary", "raspbian", "raspberry", "wolfi", "void", "alpaquita",
	"alt linux", "amazon linux", "aosc", "artix", "bluefin", "garuda",
	"instantos", "mabox", "mariner", "nobara", "uos", "opencloudos",
	"euleros", "oracle linux", "pikaos", "solus", "ultramarine",
}

// ResolvePersona extracts the complete client telemetry persona from an account's
// effective User-Agent, originator, and configured official version.
func ResolvePersona(userAgent, originator, officialVersion string) Persona {
	ver := cmp.Or(strings.TrimSpace(officialVersion), DefaultOfficialVersion)
	orig := strings.TrimSpace(originator)
	ua := strings.TrimSpace(userAgent)

	m := officialUARE.FindStringSubmatch(ua)
	if m == nil {
		return fallbackPersona(ua, orig, ver)
	}

	uaOrig := strings.TrimSpace(m[1])
	uaVer, sysInside, term, clientInside := m[2], m[3], m[4], m[5]
	if uaVer != "" {
		ver = uaVer
	}
	suffixClientName, suffixClientVer := splitClientSuffix(clientInside)
	if orig == "" {
		if uaOrig != "" && uaOrig != WhamOriginator {
			orig = uaOrig
		} else if suffixClientName != "" && suffixClientName != WhamOriginator {
			orig = suffixClientName
		} else {
			orig = DefaultOriginator
		}
	}
	clientName := cmp.Or(suffixClientName, orig)
	clientVer := cmp.Or(suffixClientVer, ver)
	rpcTransport := resolveRPCTransport(orig, clientName)

	osLabel, archRaw := splitSysInside(sysInside)
	osType, osVer := splitOSTypeAndVersion(osLabel)
	runtimeOS, sandbox := classifyOSFamily(osType)
	otelOS := SanitizeMetricTagValue(osType)
	if otelOS == "unspecified" {
		otelOS = defaultOtelOSForRuntime(runtimeOS)
	}
	arch := normalizePersonaArch(archRaw, runtimeOS)
	whamUA := WhamOriginator + "/" + ver + " (" + sysInside + ") " + term

	return Persona{
		AppVersion:    ver,
		Originator:    orig,
		ClientName:    clientName,
		ClientVersion: clientVer,
		RPCTransport:  rpcTransport,
		UserAgent:     ua,
		WhamUserAgent: whamUA,
		RuntimeOS:     runtimeOS,
		OtelOS:        otelOS,
		OSVersion:     cmp.Or(osVer, "Unknown"),
		Arch:          arch,
		Terminal:      cmp.Or(term, "xterm-256color"),
		Sandbox:       sandbox,
		ColsBucket:    DefaultColsBucket,
		RowsBucket:    DefaultRowsBucket,
	}
}

func fallbackPersona(ua, orig, ver string) Persona {
	orig = cmp.Or(orig, DefaultOriginator)
	runtimeOS, otelOS, osVer, arch, term, sandbox := hostDefaultOSProfile()
	if ua != "" {
		// Still inspect parenthesized system token if partially present.
		if open := strings.IndexByte(ua, '('); open >= 0 {
			if end := strings.IndexByte(ua[open+1:], ')'); end >= 0 {
				inside := ua[open+1 : open+1+end]
				osLabel, archRaw := splitSysInside(inside)
				if osLabel != "" {
					osType, parsedVer := splitOSTypeAndVersion(osLabel)
					runtimeOS, sandbox = classifyOSFamily(osType)
					if s := SanitizeMetricTagValue(osType); s != "unspecified" {
						otelOS = s
					}
					if parsedVer != "" {
						osVer = parsedVer
					}
				}
				if archRaw != "" {
					arch = normalizePersonaArch(archRaw, runtimeOS)
				}
			}
		}
	}
	osLabel := strings.ReplaceAll(otelOS, "_", " ") + " " + osVer
	whamUA := ua
	if whamUA == "" {
		whamUA = fmt.Sprintf("%s/%s (%s; %s) %s", WhamOriginator, ver, osLabel, arch, term)
	}
	effUA := ua
	if effUA == "" {
		effUA = fmt.Sprintf("%s/%s (%s; %s) %s (%s; %s)", orig, ver, osLabel, arch, term, orig, ver)
	}
	return Persona{
		AppVersion:    ver,
		Originator:    orig,
		ClientName:    orig,
		ClientVersion: ver,
		RPCTransport:  resolveRPCTransport(orig, orig),
		UserAgent:     effUA,
		WhamUserAgent: whamUA,
		RuntimeOS:     runtimeOS,
		OtelOS:        otelOS,
		OSVersion:     osVer,
		Arch:          arch,
		Terminal:      term,
		Sandbox:       sandbox,
		ColsBucket:    DefaultColsBucket,
		RowsBucket:    DefaultRowsBucket,
	}
}

func splitClientSuffix(inside string) (clientName, clientVer string) {
	s := strings.TrimSpace(inside)
	if s == "" {
		return "", ""
	}
	if semi := strings.IndexByte(s, ';'); semi >= 0 {
		return strings.TrimSpace(s[:semi]), strings.TrimSpace(s[semi+1:])
	}
	return s, ""
}

func resolveRPCTransport(originator, clientName string) string {
	for _, candidate := range []string{strings.TrimSpace(originator), strings.TrimSpace(clientName)} {
		if strings.EqualFold(candidate, "Codex Desktop") || strings.HasPrefix(candidate, "Codex ") {
			return "stdio"
		}
	}
	return "in_process"
}

func hostDefaultOSProfile() (runtimeOS, otelOS, osVer, arch, term, sandbox string) {
	switch runtime.GOOS {
	case "darwin":
		runtimeOS, otelOS, osVer, term, sandbox = "macos", "Mac_OS", "15.3.0", "Apple_Terminal/455", "seatbelt"
	case "windows":
		runtimeOS, otelOS, osVer, term, sandbox = "windows", "Windows", "10.0.22631", "WindowsTerminal", "windows_sandbox"
	default:
		runtimeOS, otelOS, osVer, term, sandbox = "linux", "Linux", "6.8.0", "xterm-256color", "seccomp"
	}
	arch = normalizePersonaArch(runtime.GOARCH, runtimeOS)
	return
}

func splitSysInside(inside string) (osLabel, arch string) {
	if semi := strings.IndexByte(inside, ';'); semi >= 0 {
		return strings.TrimSpace(inside[:semi]), strings.TrimSpace(inside[semi+1:])
	}
	return strings.TrimSpace(inside), ""
}

func splitOSTypeAndVersion(osLabel string) (osType, osVer string) {
	s := strings.TrimSpace(osLabel)
	if s == "" {
		return "Linux", "Unknown"
	}
	if strings.HasSuffix(s, " Rolling Release") {
		return strings.TrimSpace(strings.TrimSuffix(s, " Rolling Release")), "Rolling Release"
	}
	if idx := strings.LastIndexByte(s, ' '); idx > 0 {
		return strings.TrimSpace(s[:idx]), strings.TrimSpace(s[idx+1:])
	}
	return s, "Unknown"
}

func classifyOSFamily(osType string) (runtimeOS, sandbox string) {
	lower := strings.ToLower(strings.TrimSpace(osType))
	switch {
	case strings.HasPrefix(lower, "mac os"),
		strings.HasPrefix(lower, "macos"),
		strings.HasPrefix(lower, "mac_os"),
		strings.HasPrefix(lower, "darwin"):
		return "macos", "seatbelt"
	case strings.HasPrefix(lower, "windows"):
		return "windows", "windows_sandbox"
	case strings.Contains(lower, "linux"):
		return "linux", "seccomp"
	}
	for _, p := range linuxDistroPrefixes {
		if strings.HasPrefix(lower, p) {
			return "linux", "seccomp"
		}
	}
	return "linux", "seccomp"
}

func defaultOtelOSForRuntime(runtimeOS string) string {
	switch runtimeOS {
	case "macos":
		return "Mac_OS"
	case "windows":
		return "Windows"
	default:
		return "Linux"
	}
}

func normalizePersonaArch(raw, runtimeOS string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "x86_64", "amd64":
		return "x86_64"
	case "aarch64":
		return "aarch64"
	case "arm64":
		if runtimeOS == "macos" || runtimeOS == "windows" {
			return "arm64"
		}
		// Keep explicit "arm64" if came from UA, except host GOARCH fallback on linux.
		if raw == runtime.GOARCH && runtimeOS == "linux" {
			return "aarch64"
		}
		return "arm64"
	case "x86", "386", "i686":
		return "x86"
	default:
		if trimmed := strings.TrimSpace(raw); trimmed != "" && trimmed != "unknown" {
			return trimmed
		}
		if runtimeOS == "macos" || runtimeOS == "windows" {
			if runtime.GOARCH == "arm64" {
				return "arm64"
			}
		}
		if runtime.GOARCH == "arm64" {
			return "aarch64"
		}
		return "x86_64"
	}
}

// SanitizeMetricTagValue ports codex-rs/utils/string/src/lib.rs:sanitize_metric_tag_value:
// preserves ASCII [A-Za-z0-9._-/], replaces all other runes with '_', trims
// outer '_', and returns "unspecified" when empty or non-alphanumeric.
func SanitizeMetricTagValue(value string) string {
	const maxLen = 256
	var sb strings.Builder
	sb.Grow(len(value))
	for _, ch := range value {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == '.' || ch == '_' || ch == '-' || ch == '/' {
			sb.WriteRune(ch)
		} else {
			sb.WriteByte('_')
		}
	}
	trimmed := strings.Trim(sb.String(), "_")
	hasAlnum := false
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			hasAlnum = true
			break
		}
	}
	if trimmed == "" || !hasAlnum {
		return "unspecified"
	}
	if len(trimmed) > maxLen {
		return trimmed[:maxLen]
	}
	return trimmed
}

// ProxyFingerprint returns "direct" when proxyURL is empty, or the 16-char
// lowercase hex prefix (first 8 bytes) of SHA-256 over the scheme-normalized
// proxy URL, matching sub2api-codex-cli cookies.rs:proxy_fingerprint.
func ProxyFingerprint(proxyURL string) string {
	raw := strings.TrimSpace(proxyURL)
	if raw == "" {
		return "direct"
	}
	normalized := raw
	if parsed, err := url.Parse(raw); err == nil && parsed.Scheme != "" && len(raw) >= len(parsed.Scheme) {
		normalized = strings.ToLower(parsed.Scheme) + raw[len(parsed.Scheme):]
	}
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:8])
}

// FormatAccountProxyURL converts an Account's proxy metadata into a canonical
// proxy URL suitable for ProxyFingerprint ("" when the account uses direct egress).
func FormatAccountProxyURL(acc *pluginv1.Account) string {
	p := pluginsdk.AccountProxyOf(acc)
	if p == nil || strings.TrimSpace(p.Host) == "" || p.Port <= 0 {
		return ""
	}
	scheme := cmp.Or(strings.ToLower(strings.TrimSpace(p.Protocol)), "http")
	u := &url.URL{
		Scheme: scheme,
		Host:   p.Host + ":" + strconv.Itoa(p.Port),
	}
	if p.Username != "" || p.Password != "" {
		u.User = url.UserPassword(p.Username, p.Password)
	}
	return u.String()
}

// managedConfigPlans is the exact 13-plan set from codex-rs/cloud-config/src/chatgpt.rs
// (plan_requires_managed_config: is_business_like || is_education_like || enterprise | sci | sci_plus).
// Note: "team", "plus", "pro", "free", "go" are intentionally excluded.
var managedConfigPlans = map[string]bool{
	"business":                   true,
	"ent26":                      true,
	"hc_consumption":             true,
	"law":                        true,
	"finserv":                    true,
	"enterprise_cbp_automation":  true,
	"enterprise_cbp_usage_based": true,
	"enterprise":                 true,
	"hc":                         true, // serde alias for Enterprise in codex-rs/protocol/src/auth.rs
	"edu":                        true,
	"education":                  true, // serde alias for Edu in codex-rs/protocol/src/auth.rs
	"edu_plus":                   true,
	"edu_pro":                    true,
	"sci":                        true,
	"sci_plus":                   true,
}

// IsManagedConfigPlan reports whether planType triggers /backend-api/wham/config/bundle.
func IsManagedConfigPlan(planType string) bool {
	return managedConfigPlans[strings.ToLower(strings.TrimSpace(planType))]
}

// AccountInstallationID derives a deterministic UUIDv4 installation ID for accountID
// when the account credentials do not carry an explicit installation_id.
func AccountInstallationID(accountID int64) string {
	sum := sha256.Sum256([]byte("codex-installation:" + strconv.FormatInt(accountID, 10)))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return formatUUIDBytes(b)
}
