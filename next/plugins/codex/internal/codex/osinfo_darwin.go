//go:build darwin

package codex

import "os"

func detectHostOSLabel() string {
	if raw, err := os.ReadFile("/System/Library/CoreServices/SystemVersion.plist"); err == nil {
		if ver := parseMacOSProductVersion(string(raw)); ver != "" {
			return macOSLabel(ver)
		}
	}
	return "Mac OS 15.0.0"
}

func hostSandbox() string {
	return "seatbelt"
}

// legacyHostOSLabel is the former macOS reading (osinfo_legacy.go).
func legacyHostOSLabel() string {
	if raw, err := os.ReadFile("/System/Library/CoreServices/SystemVersion.plist"); err == nil {
		if ver := parseMacOSProductVersion(string(raw)); ver != "" {
			return "Mac OS " + ver
		}
	}
	return "Mac OS 15.0"
}
