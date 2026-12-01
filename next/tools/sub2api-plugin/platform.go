package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pkgsig"
)

// A package carries the runtimes of one platform (runtimes/<os>-<arch>/);
// the store's version entries list a package per platform key
// (manifest.KnownPlatforms). Packages packed before carry both Linux
// platforms; the store still serves those for both keys.

// parsePlatform reads an os/arch flag value (or an os-arch key) as a
// platform key.
func parsePlatform(s string) (string, error) {
	key := strings.Replace(s, "/", "-", 1)
	if _, _, ok := manifest.SplitPlatform(key); !ok || strings.Contains(key, "/") {
		return "", fmt.Errorf("bad platform %q (want os/arch, e.g. linux/amd64)", s)
	}
	return key, nil
}

// runtimeDirs lists the platform keys of the directories below runtimes/.
func runtimeDirs(files map[string][]byte) []string {
	var out []string
	for p := range files {
		rest, ok := strings.CutPrefix(p, pkgsig.RuntimesDir)
		if !ok {
			continue
		}
		if dir, _, ok := strings.Cut(rest, "/"); ok && !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	slices.Sort(out)
	return out
}

// hasPlatformBinary reports whether files hold the plugin binary of tpl for
// a platform key.
func hasPlatformBinary(files map[string][]byte, tpl, plat string) bool {
	goos, goarch, ok := manifest.SplitPlatform(plat)
	return ok && check.HasBinary(files, check.BinaryPath(tpl, goos, goarch), goos)
}

// keepPlatform drops the runtimes of every platform but plat and returns
// what it dropped.
func keepPlatform(files map[string][]byte, plat string) []string {
	var dropped []string
	for _, dir := range runtimeDirs(files) {
		if dir == plat {
			continue
		}
		dropped = append(dropped, dir)
		prefix := pkgsig.RuntimesDir + dir + "/"
		for p := range files {
			if strings.HasPrefix(p, prefix) {
				delete(files, p)
			}
		}
	}
	return dropped
}

// packagePlatform is the one platform of a package: its only runtimes/
// directory, holding the plugin binary. A package with several platforms
// (packed before packages carried one) or none fails.
func packagePlatform(files map[string][]byte, m *manifest.Manifest) (string, error) {
	dirs := runtimeDirs(files)
	if len(dirs) != 1 {
		return "", fmt.Errorf("the package carries %d platforms (%s), a store package carries exactly one", len(dirs), strings.Join(dirs, ", "))
	}
	if m.Entry.GRPC == nil || !hasPlatformBinary(files, m.Entry.GRPC.Binaries, dirs[0]) {
		return "", fmt.Errorf("the package has no plugin binary for %s", dirs[0])
	}
	return dirs[0], nil
}

// withoutRuntimes is files less runtimes/: what a version's platform
// packages share.
func withoutRuntimes(files map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(files))
	for p, b := range files {
		if !strings.HasPrefix(p, pkgsig.RuntimesDir) {
			out[p] = b
		}
	}
	return out
}
