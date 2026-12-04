package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// The internal IR is not a stable API: build warns of every package of the
// plugin's own module that imports it for one of the targets built, and of
// none that only reaches it through the SDK (irwire imports it too).
func TestBuildWarnsOfCanonImports(t *testing.T) {
	const self = "github.com/Sub2API-Devs/sup2api/next/tools/sub2api-plugin/testdata/canonplugin"
	plugin := filepath.Join("testdata", "canonplugin")
	linux := []string{"linux/amd64", "linux/arm64"}
	got := unstableImports(plugin, ".", nil, linux)
	if len(got) != 1 || !strings.HasPrefix(got[0], self+"/inner imports "+canonPkg+":") {
		t.Fatalf("warnings = %q, want one for %s/inner", got, self)
	}
	// A file only another target compiles is found when that target is built.
	got = unstableImports(plugin, ".", nil, append(linux, "windows/amd64"))
	if len(got) != 2 || !strings.HasPrefix(got[0], self+"/inner imports ") || !strings.HasPrefix(got[1], self+"/onwindows imports ") {
		t.Fatalf("warnings = %q, want one each for inner and onwindows", got)
	}
	if got := unstableImports(filepath.Join("testdata", "sdkplugin"), ".", nil, linux); len(got) != 0 {
		t.Fatalf("through the SDK only: warnings = %q, want none", got)
	}
	// A package list that cannot be read is the build's to report.
	if got := unstableImports(t.TempDir(), "./missing", nil, linux); got != nil {
		t.Fatalf("unreadable package: warnings = %q, want none", got)
	}
}
