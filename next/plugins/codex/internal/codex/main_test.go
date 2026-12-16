package codex

import (
	"fmt"
	"os"
	"testing"
)

// TestMain gives the package the socket directory the core gives a plugin
// (go-plugin's PLUGIN_UNIX_SOCKET_DIR) when the environment has none: with
// a bundled helper found (SUB2API_CODEX_CLI), Init needs it for the shared
// state service and refuses a helper on TCP.
func TestMain(m *testing.M) {
	os.Exit(func() int {
		if os.Getenv("PLUGIN_UNIX_SOCKET_DIR") == "" {
			dir, err := os.MkdirTemp("", "cx")
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			defer os.RemoveAll(dir)
			_ = os.Setenv("PLUGIN_UNIX_SOCKET_DIR", dir)
		}
		return m.Run()
	}())
}
