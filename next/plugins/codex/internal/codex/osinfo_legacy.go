package codex

import (
	"os"
	"runtime"
	"strings"
)

// The plugin's default identity before it emulated the official TUI
// (codex_cli_rs, no client suffix, the raw release string as the OS
// version). Kept only to recognize stored values equal to that default
// (agent.go explicitUserAgent): they follow the current default.

// legacyDefaultVersions are the Codex CLI versions the former codex_cli_rs default named.
var legacyDefaultVersions = []string{"0.172.0", "0.173.0", "0.174.0"}

// legacyTUIDefaultVersions are the former codex-tui default versions of this host.
var legacyTUIDefaultVersions = []string{"0.174.0", "0.175.0", "0.177.3"}

// legacyDefaultUserAgents are the former default User-Agents of this host.
var legacyDefaultUserAgents = func() map[string]bool {
	term := detectTerminalFrom(os.LookupEnv)
	if term == "unknown" {
		term = defaultPresetTerminalForGOOS(runtime.GOOS)
	}
	arch := officialArch()
	legacyOS := legacyHostOSLabel()
	hostOS := detectHostOSLabel()
	m := make(map[string]bool, len(legacyDefaultVersions)+len(legacyTUIDefaultVersions))
	for _, v := range legacyDefaultVersions {
		m[sanitizeUserAgentASCII(LegacyOriginator+"/"+v+" ("+legacyOS+"; "+arch+") "+term)] = true
	}
	for _, v := range legacyTUIDefaultVersions {
		m[sanitizeUserAgentASCII(OfficialOriginator+"/"+v+" ("+hostOS+"; "+arch+") "+term+" ("+OfficialOriginator+"; "+v+")")] = true
	}
	return m
}()

// legacyLinuxOSRelease is the former os-release reading: "{distro} {VERSION_ID}".
func legacyLinuxOSRelease(content string) string {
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
