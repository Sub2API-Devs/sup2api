package registry

import (
	"context"
	"fmt"

	"gorm.io/gorm"

	pluginpkg "github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
)

// TrustVerifier checks packages before unpacking (archive integrity, manifest
// identity and recorded revocation state via pkg.VerifyRecorded). lim bounds
// unpacking and should match the upload limits.
func TrustVerifier(q *gorm.DB, lim pluginpkg.Limits) PackageVerifier {
	return func(ctx context.Context, key, version string, data []byte) error {
		p, err := pluginpkg.Open(data, lim)
		if err != nil {
			return err
		}
		if p.Manifest.ID() != key || p.Manifest.Version != version {
			return fmt.Errorf("package manifest identifies %s@%s", p.Manifest.ID(), p.Manifest.Version)
		}
		return pluginpkg.VerifyRecorded(ctx, q, p)
	}
}
