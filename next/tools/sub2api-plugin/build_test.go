package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// The internal IR is not a stable API: build warns of every package of the
// plugin's own module that imports it, and of none that only reaches it
// through the SDK (irwire imports it too).
func TestBuildWarnsOfCanonImports(t *testing.T) {
	const self = "github.com/Sub2API-Devs/sup2api/next/tools/sub2api-plugin/testdata/canonplugin"
	got := unstableImports(filepath.Join("testdata", "canonplugin"), ".", nil)
	if len(got) != 1 || !strings.HasPrefix(got[0], self+"/inner imports "+canonPkg+":") {
		t.Fatalf("warnings = %q, want one for %s/inner", got, self)
	}
	if got := unstableImports(filepath.Join("..", "..", "plugins", "anthropic"), ".", nil); len(got) != 0 {
		t.Fatalf("anthropic: warnings = %q, want none", got)
	}
	// A package list that cannot be read is the build's to report.
	if got := unstableImports(t.TempDir(), "./missing", nil); got != nil {
		t.Fatalf("unreadable package: warnings = %q, want none", got)
	}
}
