// Package pkgsig defines the shared-content digest of .s2plugin archives used
// by multi-platform packaging and registry verification.
//
// SharedDigest (hex sha256) is computed over the canonical text:
//
//	sub2api-plugin-shared-digest-v1\n
//	<sha256 hex of manifest.json>  manifest.json\n
//	<sha256 hex of file>  <path>\n        (every other non-runtime file, sorted by path)
//
// Paths are slash-separated, relative to the package root; signature.json (if
// present in legacy packages) and files under runtimes/ are excluded;
// directories are not listed.
package pkgsig

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const (
	// SignatureFile is the legacy signature file name, ignored by the host and
	// excluded from shared digests so legacy archives compare identically.
	SignatureFile = "signature.json"
	ManifestFile  = "manifest.json"
	// RuntimesDir is the package directory of the platform binaries
	// (runtimes/<os>-<arch>/).
	RuntimesDir = "runtimes/"
)

// SharedDigest is the digest of what a version's packages for different
// platforms share: manifest.json and every non-runtime file except legacy
// signature.json. Every platform package of one version has the same shared
// digest, so the consent, UI assets and migrations reviewed for one apply to
// all. Its canonical text starts "sub2api-plugin-shared-digest-v1".
func SharedDigest(files map[string][]byte) (string, error) {
	return digest("sub2api-plugin-shared-digest-v1", files, func(p string) bool { return strings.HasPrefix(p, RuntimesDir) })
}

// digest writes the canonical text under header, leaving out signature.json
// and the paths skip reports.
func digest(header string, files map[string][]byte, skip func(string) bool) (string, error) {
	m, ok := files[ManifestFile]
	if !ok {
		return "", errors.New("pkgsig: manifest.json missing")
	}
	var b strings.Builder
	b.WriteString(header + "\n")
	fmt.Fprintf(&b, "%s  %s\n", sum(m), ManifestFile)
	paths := make([]string, 0, len(files))
	for p := range files {
		if p == ManifestFile || p == SignatureFile || skip(p) {
			continue
		}
		if strings.Contains(p, "\\") || strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
			return "", fmt.Errorf("pkgsig: invalid path %q", p)
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		fmt.Fprintf(&b, "%s  %s\n", sum(files[p]), p)
	}
	return "sha256:" + sum([]byte(b.String())), nil
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
