package bridge

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/clibin"
)

const (
	// CLIBinEnv names the environment variable holding an explicit sub2api-codex-cli path.
	CLIBinEnv = "CODEX_HUB_CLI_BIN"

	sourceExplicit = "explicit"
	sourceEmbedded = "embedded"
)

// ErrBinaryNotFound indicates that no sub2api-codex-cli is available to run.
var ErrBinaryNotFound = errors.New("bridge: sub2api-codex-cli binary not found")

// cliBinary is one resolved sub2api-codex-cli executable. sha256 is set for the embedded one only.
type cliBinary struct {
	path   string
	source string
	sha256 string
}

// binarySource resolves the executable before every spawn, so an embedded binary that was removed or altered
// while the hub was running is extracted again.
type binarySource struct {
	explicit string
	stateDir string
}

// newBinarySource picks the explicit path when one is configured, else the embedded binary.
func newBinarySource(cliBin, stateDir string) (binarySource, error) {
	if explicit := strings.TrimSpace(cliBin); explicit != "" {
		return binarySource{explicit: explicit}, nil
	}
	if !clibin.HasEmbedded() {
		return binarySource{}, fmt.Errorf("%w: build codex-hub with -tags embedcli (linux/amd64) or set %s", ErrBinaryNotFound, CLIBinEnv)
	}
	dir, err := clibin.ResolveStateDir(stateDir)
	if err != nil {
		return binarySource{}, err
	}
	return binarySource{stateDir: dir}, nil
}

func (s binarySource) resolve() (cliBinary, error) {
	if s.explicit == "" {
		bin, err := clibin.EnsureExtracted(s.stateDir)
		return cliBinary{path: bin.Path, source: sourceEmbedded, sha256: bin.SHA256}, err
	}
	info, err := os.Stat(s.explicit)
	if err != nil {
		return cliBinary{}, fmt.Errorf("%w: %s: %w", ErrBinaryNotFound, CLIBinEnv, err)
	}
	if !info.Mode().IsRegular() {
		return cliBinary{}, fmt.Errorf("%w: %s %q is not a regular file", ErrBinaryNotFound, CLIBinEnv, s.explicit)
	}
	return cliBinary{path: s.explicit, source: sourceExplicit}, nil
}

// cleanupStale removes other embedded versions once bin is running.
func (s binarySource) cleanupStale(bin cliBinary) error {
	if bin.source != sourceEmbedded {
		return nil
	}
	return clibin.CleanupStale(s.stateDir, bin.sha256)
}
