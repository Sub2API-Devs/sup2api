//go:build darwin

package persona

import "os"

// DetectHostOSLabel reads macOS ProductVersion purely from SystemVersion.plist.
func DetectHostOSLabel() string {
	if raw, err := os.ReadFile("/System/Library/CoreServices/SystemVersion.plist"); err == nil {
		if ver := ParseMacOSProductVersion(string(raw)); ver != "" {
			return MacOSLabel(ver)
		}
	}
	return "Mac OS 15.0.0"
}

// HostSandbox returns the official codex-rs sandbox tag for the current GOOS.
func HostSandbox() string {
	return "seatbelt"
}

func legacyHostOSLabel() string {
	if raw, err := os.ReadFile("/System/Library/CoreServices/SystemVersion.plist"); err == nil {
		if ver := ParseMacOSProductVersion(string(raw)); ver != "" {
			return "Mac OS " + ver
		}
	}
	return "Mac OS 15.0"
}
