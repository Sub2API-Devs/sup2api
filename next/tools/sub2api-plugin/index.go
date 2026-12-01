package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"time"
)

// Market index format v2, CONTRACTS §11.1, built from the registry files
// (CONTRACTS §135). Unsigned: the trust is the registry's review.
const indexFormatVersion = 2

type marketIndex struct {
	Version     int            `json:"version"`
	GeneratedAt string         `json:"generated_at"`
	Publishers  []regPublisher `json:"publishers"`
	Plugins     []indexPlugin  `json:"plugins"`
}

type indexPlugin struct {
	regPlugin
	Versions []regVersion `json:"versions"`
}

// cmdIndex validates a registry checkout and writes its index.json.
func cmdIndex(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("index", stderr)
	root := fs.String("registry", "", "registry checkout (publishers/, plugins/) (required)")
	out := fs.String("out", "", "output file (default: stdout)")
	dev := fs.Bool("dev", false, "a local market: versions need not name a GitHub release (relative urls)")
	if err := parseNoArgs(fs, args); err != nil {
		return err
	}
	if *root == "" {
		return errors.New("--registry is required")
	}
	reg, err := loadRegistry(*root, *dev)
	if err != nil {
		return err
	}
	raw, err := encodeJSON(buildIndex(reg, time.Now().UTC()))
	if err != nil {
		return err
	}
	if *out == "" {
		_, err = stdout.Write(raw)
		return err
	}
	if err := os.WriteFile(*out, raw, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "wrote %s (%d publishers, %d plugins)\n", *out, len(reg.publishers), len(reg.plugins))
	return nil
}

// indexVersion is a version as index.json lists it: with artifacts, which a
// legacy version gets for both platforms (its one package), keeping its
// top-level url, sha256 and size for cores that read only those. A version
// listing artifacts has no top-level package, so such a core finds nothing
// to install (its host_compat excludes those cores too).
func indexVersion(v *regVersion) regVersion {
	out := *v
	out.Artifacts = v.platforms()
	return out
}

// buildIndex lists every publisher by id, the plugins in registry order
// (sortedPlugins) and each plugin's versions newest first.
func buildIndex(reg *registry, now time.Time) *marketIndex {
	idx := &marketIndex{Version: indexFormatVersion, GeneratedAt: now.Format(time.RFC3339),
		Publishers: []regPublisher{}, Plugins: []indexPlugin{}}
	for _, id := range slices.Sorted(maps.Keys(reg.publishers)) {
		idx.Publishers = append(idx.Publishers, *reg.publishers[id])
	}
	for _, e := range reg.sortedPlugins() {
		p := indexPlugin{regPlugin: e.plugin, Versions: []regVersion{}}
		for _, v := range e.sortedVersions() {
			p.Versions = append(p.Versions, indexVersion(v))
		}
		idx.Plugins = append(idx.Plugins, p)
	}
	return idx
}
