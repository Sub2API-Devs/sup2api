package persona

import (
	"crypto/sha256"
	"encoding/binary"
	"strings"
)

// macosPresetOSLabels are os_info 3.14.0 labels of the Apple Silicon macOS releases a new account is spread over.
// Each label matches a preset in the deployed console and plugin catalog; the first is the "MacOS · Desktop" preset.
var macosPresetOSLabels = []string{"Mac OS 15.7.1", "Mac OS 15.6.1", "Mac OS 15.5.0", "Mac OS 15.4.1"}

// DefaultMacOSClientIdentity returns the official macOS Desktop identity a new account gets when nobody chose one.
// The same installationID always gets the same identity.
func DefaultMacOSClientIdentity(installationID string) (originator, userAgent string) {
	idx := 0
	if id := strings.TrimSpace(installationID); id != "" {
		sum := sha256.Sum256([]byte(id))
		idx = int(binary.BigEndian.Uint64(sum[:8]) % uint64(len(macosPresetOSLabels)))
	}
	return DesktopOriginator, FormatDesktopUserAgent(macosPresetOSLabels[idx], "arm64", "unknown")
}
