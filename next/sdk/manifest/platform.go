package manifest

import (
	"slices"
	"strings"
)

// Package platforms. A .s2plugin carries the runtimes of one platform
// (runtimes/<os>-<arch>/); the store's version entries say which platforms a
// version has a package for. A platform key is "<os>-<arch>", the directory
// name below runtimes/ (CONTRACTS §11.1).

// KnownPlatforms are the platform keys a store version may list. The core
// runs on Linux only.
var KnownPlatforms = []string{"linux-amd64", "linux-arm64"}

// PlatformKey returns the platform key of goos/goarch.
func PlatformKey(goos, goarch string) string { return goos + "-" + goarch }

// SplitPlatform splits a platform key into os and arch; ok is false unless
// both are non-empty.
func SplitPlatform(key string) (goos, goarch string, ok bool) {
	goos, goarch, ok = strings.Cut(key, "-")
	return goos, goarch, ok && goos != "" && goarch != "" && !strings.Contains(goarch, "-")
}

// KnownPlatform reports whether key is one of KnownPlatforms.
func KnownPlatform(key string) bool { return slices.Contains(KnownPlatforms, key) }
