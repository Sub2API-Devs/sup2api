package bridge

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/subhub/clibin"
)

const (
	sourceExplicit = "explicit"
	sourceEmbedded = "embedded"
)

// ErrBinaryNotFound indicates that no helper is available to run.
var ErrBinaryNotFound = errors.New("bridge: helper binary not found")

// cliBinary is one resolved helper executable. sha256 is set for the embedded one only.
type cliBinary struct {
	path   string
	source string
	sha256 string
}

// binarySource resolves the executable before every spawn, so an embedded binary that was removed or altered
// while the hub was running is extracted again.
type binarySource struct {
	spec     clibin.Spec
	binEnv   string // the variable explicit came from, for messages
	explicit string
	stateDir string
}

// newBinarySource picks the explicit path when one is configured, else the embedded binary.
func newBinarySource(cfg Config) (binarySource, error) {
	src := binarySource{spec: cfg.BinarySpec, binEnv: cfg.CLIBinEnv, explicit: strings.TrimSpace(cfg.CLIBin)}
	if src.explicit != "" {
		return src, nil
	}
	if !src.spec.HasEmbedded() {
		return binarySource{}, fmt.Errorf("%w: build %s with -tags embedcli (linux/amd64) or set %s", ErrBinaryNotFound, src.spec.AppDirName, src.binEnv)
	}
	dir, err := src.spec.ResolveStateDir(cfg.StateDir)
	if err != nil {
		return binarySource{}, err
	}
	src.stateDir = dir
	return src, nil
}

func (s binarySource) resolve() (cliBinary, error) {
	if s.explicit == "" {
		bin, err := s.spec.EnsureExtracted(s.stateDir)
		return cliBinary{path: bin.Path, source: sourceEmbedded, sha256: bin.SHA256}, err
	}
	info, err := os.Stat(s.explicit)
	if err != nil {
		return cliBinary{}, fmt.Errorf("%w: %s: %w", ErrBinaryNotFound, s.binEnv, err)
	}
	if !info.Mode().IsRegular() {
		return cliBinary{}, fmt.Errorf("%w: %s %q is not a regular file", ErrBinaryNotFound, s.binEnv, s.explicit)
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
