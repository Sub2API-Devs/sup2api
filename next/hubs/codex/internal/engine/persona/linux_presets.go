package persona

import (
	"crypto/sha256"
	"encoding/binary"
	"strings"
)

// linuxPresetOSLabels are os_info 3.14.0 labels of the distributions a new account is spread over. The first one is
// the "Linux · CLI" preset of the console.
var linuxPresetOSLabels = []string{"Ubuntu 24.4.0", "Ubuntu 22.4.0", "Debian 12.0.0", "Fedora 41.0.0"}

// DefaultLinuxClientIdentity returns the official Linux CLI identity a new account gets when nobody chose one. The
// same installationID always gets the same identity.
func DefaultLinuxClientIdentity(installationID string) (originator, userAgent string) {
	idx := 0
	if id := strings.TrimSpace(installationID); id != "" {
		sum := sha256.Sum256([]byte(id))
		idx = int(binary.BigEndian.Uint64(sum[:8]) % uint64(len(linuxPresetOSLabels)))
	}
	return TUIOriginator, FormatCodexUserAgent(TUIOriginator, linuxPresetOSLabels[idx], "x86_64", DefaultPresetTerminalForGOOS("linux"))
}
