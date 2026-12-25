package codexprim

import "strings"

// LinuxDistroPrefixes is the single authoritative lower-cased prefix table for
// Linux distribution labels emitted by os_info 3.14.0 and common Linux presets.
var LinuxDistroPrefixes = []string{
	"ubuntu", "debian", "arch", "fedora", "alpine",
	"rocky", "alma", "redhat", "red hat", "centos",
	"nixos", "opensuse", "suse", "manjaro", "mint",
	"pop", "kali", "gentoo", "endeavouros", "cachyos",
	"zorin", "elementary", "raspberry pi", "raspbian", "wolfi",
	"void", "alpaquita", "alt linux", "amazon linux", "aosc",
	"artix", "bluefin", "garuda", "instantos", "mabox",
	"mariner", "nobara", "uos", "opencloudos", "euleros",
	"oracle linux", "pikaos", "solus", "ultramarine", "openkylin",
	"deepin", "kylin",
}

// ExtractUserAgentOSSegment extracts the lower-cased "<os_type> <os_version>"
// segment from the first "(<os>; <arch>)" block of a User-Agent string, or ""
// when no parenthesized system token is present.
func ExtractUserAgentOSSegment(ua string) string {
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

// ClassifyOSFamily maps a User-Agent string (or a bare OS label without '/')
// into "macos", "windows", "linux", or "" when unrecognized.
func ClassifyOSFamily(ua string) string {
	sysPart := ExtractUserAgentOSSegment(ua)
	if sysPart == "" && !strings.Contains(ua, "/") {
		sysPart = strings.ToLower(strings.TrimSpace(ua))
		if semi := strings.IndexByte(sysPart, ';'); semi >= 0 {
			sysPart = strings.TrimSpace(sysPart[:semi])
		}
	}
	if sysPart == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(sysPart, "mac_os"),
		strings.HasPrefix(sysPart, "mac os"),
		strings.HasPrefix(sysPart, "macos"),
		strings.HasPrefix(sysPart, "darwin"):
		return "macos"
	case strings.HasPrefix(sysPart, "windows"):
		return "windows"
	case strings.Contains(sysPart, "linux"):
		return "linux"
	}
	normalized := strings.ReplaceAll(sysPart, "_", " ")
	for _, p := range LinuxDistroPrefixes {
		if strings.HasPrefix(sysPart, p) || strings.HasPrefix(normalized, p) {
			return "linux"
		}
	}
	if strings.HasPrefix(sysPart, "raspberry") || strings.HasPrefix(normalized, "raspberry") {
		return "linux"
	}
	return ""
}

// IsLinuxUserAgent reports whether ua classifies as a Linux OS or distribution.
func IsLinuxUserAgent(ua string) bool {
	return ClassifyOSFamily(ua) == "linux"
}

// Internal bridge headers consumed by sub2api-codex-cli and stripped before upstream.
const (
	TLSProfileHeader = "x-sub2api-codex-tls-profile"
	ConnReuseHeader  = "x-sub2api-codex-conn-reuse"
)

// Supported outbound TLS profile identifiers matching sub2api-codex-cli TlsProfile.
const (
	TLSProfileLinuxOpensslH1  = "linux_openssl_h1"
	TLSProfileMacosRustlsH2   = "macos_rustls_h2"
	TLSProfileWindowsRustlsH2 = "windows_rustls_h2"
	TLSProfileWindowsRustlsH1 = "windows_rustls_h1"
)

// NormalizeTLSProfile canonicalizes a TLS profile name or returns "" when unknown.
func NormalizeTLSProfile(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case TLSProfileLinuxOpensslH1, "linux-openssl-h1":
		return TLSProfileLinuxOpensslH1
	case TLSProfileMacosRustlsH2, "macos-rustls-h2":
		return TLSProfileMacosRustlsH2
	case TLSProfileWindowsRustlsH2, "windows-rustls-h2":
		return TLSProfileWindowsRustlsH2
	case TLSProfileWindowsRustlsH1, "windows-rustls-h1":
		return TLSProfileWindowsRustlsH1
	default:
		return ""
	}
}

// IsValidTLSProfile reports whether raw names a supported TLS profile.
func IsValidTLSProfile(raw string) bool {
	return NormalizeTLSProfile(raw) != ""
}

// TLSProfileOSFamily returns the OS family implied by a canonical TLS profile.
func TLSProfileOSFamily(profile string) string {
	switch NormalizeTLSProfile(profile) {
	case TLSProfileMacosRustlsH2:
		return "macos"
	case TLSProfileWindowsRustlsH2, TLSProfileWindowsRustlsH1:
		return "windows"
	case TLSProfileLinuxOpensslH1:
		return "linux"
	default:
		return ""
	}
}

// TLSProfileForOSFamily returns the default TLS profile matching an OS family.
func TLSProfileForOSFamily(family string) string {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "macos":
		return TLSProfileMacosRustlsH2
	case "windows":
		return TLSProfileWindowsRustlsH2
	default:
		return TLSProfileLinuxOpensslH1
	}
}

// TLSProfileForUserAgent derives the default TLS profile matching ua's OS family.
func TLSProfileForUserAgent(ua string) string {
	return TLSProfileForOSFamily(ClassifyOSFamily(ua))
}

// DefaultSandboxForOSFamily returns the codex-rs 0.179.0 default sandbox tag
// for an OS family ("macos" -> "seatbelt", "windows" -> "windows_sandbox",
// "linux" -> "seccomp", else "").
func DefaultSandboxForOSFamily(family string) string {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "macos":
		return "seatbelt"
	case "windows":
		return "windows_sandbox"
	case "linux":
		return "seccomp"
	default:
		return ""
	}
}
