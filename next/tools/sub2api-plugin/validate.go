package main

import (
	"fmt"
	"io"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
)

// Manifest validation is the host's, not the CLI's: sdk/manifest/check holds
// the one implementation of the rules, so `pack` rejects exactly what an
// installing server would reject (ARCHITECTURE 6.6, CONTRACTS §13) instead of
// a hand-kept subset that drifted from it.
//
// check.ValidateOptions.Tooling relaxes the three checks that only an
// installing host can make: hostCompat against a host version, the runtime
// binaries and the native UI entry. checkPackage reports those itself, with
// the CLI's own messages and its --allow-missing-ui escape hatch.

// validateManifest returns the manifest problems as "field: message" lines.
func validateManifest(m *manifest.Manifest, files map[string][]byte) []string {
	invalid, _ := checkManifest(m, files)
	return invalid
}

// checkManifest returns the manifest problems and, apart from them, what the
// host accepts but tells the administrator of (check.Warnings: a converter
// of a protocol the plugin does not own, a suggested protocol nothing
// serves), both as "field: message" lines.
func checkManifest(m *manifest.Manifest, files map[string][]byte) (invalid, warnings []string) {
	problems, warns := check.Check(m, files, check.ValidateOptions{Tooling: true})
	return fieldLines(problems), fieldLines(warns)
}

func fieldLines(fields []check.FieldError) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = f.Field + ": " + f.Message
	}
	return out
}

// cmdValidate holds a plugin directory's manifest, and the files it
// references, to the host's rules without packing it: what pack checks
// before the build's outputs (the runtimes, the native UI entry) exist. The
// warnings go to stderr and do not fail it.
func cmdValidate(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("validate", stderr)
	dir := fs.String("dir", ".", "plugin directory")
	overlay := fs.String("overlay", "", "overlay directory")
	if err := parseNoArgs(fs, args); err != nil {
		return err
	}
	ov, err := resolveOverlay(*dir, *overlay)
	if err != nil {
		return err
	}
	pk, err := collectShared(*dir, ov, packOptions{allowMissingUI: true})
	if err != nil {
		return err
	}
	for _, w := range pk.warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	fmt.Fprintln(stdout, pk.m.Key, pk.m.Version, "ok")
	return nil
}
