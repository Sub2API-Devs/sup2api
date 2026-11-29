//go:build darwin

package codex

import "os"

func detectHostOSLabel() string {
	if raw, err := os.ReadFile("/System/Library/CoreServices/SystemVersion.plist"); err == nil {
		if ver := parseMacOSProductVersion(string(raw)); ver != "" {
			return "Mac OS " + ver
		}
	}
	return "Mac OS 15.0"
}

func hostSandbox() string {
	return "seatbelt"
}
