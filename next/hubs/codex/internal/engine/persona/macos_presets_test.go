package persona

import (
	"fmt"
	"slices"
	"testing"
)

func TestDefaultMacOSClientIdentity(t *testing.T) {
	if orig, ua := DefaultMacOSClientIdentity("  "); orig != DesktopOriginator || ua != DefaultUserAgent {
		t.Fatalf("empty installationID = (%q, %q), want (%q, %q)", orig, ua, DesktopOriginator, DefaultUserAgent)
	}
	seen := map[string]bool{}
	for i := range 64 {
		id := fmt.Sprintf("install-%d", i)
		orig, ua := DefaultMacOSClientIdentity(id)
		if _, again := DefaultMacOSClientIdentity(" " + id + "\n"); again != ua {
			t.Fatalf("non-deterministic UA for %q: %q vs %q", id, ua, again)
		}
		if orig != DesktopOriginator {
			t.Fatalf("originator = %q, want %q", orig, DesktopOriginator)
		}
		p := ResolvePersona(ua, orig, OfficialVersion)
		if p.RuntimeOS != "macos" || p.Arch != "arm64" || p.Sandbox != "seatbelt" || p.TLSProfile() != "rustls" {
			t.Fatalf("resolved persona for %q = %+v", ua, p)
		}
		label := p.OtelOS + " " + p.OSVersion
		seen[label] = true
		wantLabel := "Mac OS " + p.OSVersion
		if !slices.Contains(macosPresetOSLabels, wantLabel) {
			t.Fatalf("unexpected macOS preset label %q not in %v", wantLabel, macosPresetOSLabels)
		}
	}
	if len(seen) != len(macosPresetOSLabels) {
		t.Fatalf("saw %d distinct macOS versions, want all %d: %v", len(seen), len(macosPresetOSLabels), seen)
	}
}
