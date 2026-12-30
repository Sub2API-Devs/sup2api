//go:build !embedcli

package clibin

import (
	"strings"
	"testing"
)

func TestSpecWithoutTheEmbeddedHelper(t *testing.T) {
	_, err := Spec().EnsureExtracted(t.TempDir())
	if Spec().HasEmbedded() || err == nil || !strings.Contains(err.Error(), "-tags embedcli") {
		t.Fatalf("err = %v", err)
	}
}
