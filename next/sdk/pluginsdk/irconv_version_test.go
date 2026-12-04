package pluginsdk

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
)

// The conversion library is released with the SDK, under its version.
func TestConversionLibraryVersion(t *testing.T) {
	if irconv.LibraryVersion != SDKVersion {
		t.Errorf("irconv.LibraryVersion is %s, the SDK is %s", irconv.LibraryVersion, SDKVersion)
	}
}
