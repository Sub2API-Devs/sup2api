package pkg

import (
	"context"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg/pkgtest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

func TestTrustVerify(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	ts := NewTrustStore()
	open := func(b []byte) *Package {
		t.Helper()
		p, err := Open(b, Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	// First-party unsigned upload: read-only preview returns ID 0 and official trust,
	// write Verify registers sub2api as official with SigUnsigned.
	firstParty := open(pkgtest.Build(pkgtest.Guard("guard", "0.1.0", "sub2api"), pkgtest.Key{}))
	if v, err := ts.VerifyReadOnly(ctx, db.Gorm, firstParty); err != nil || v.Trust != TrustOfficial || v.PublisherID == nil || *v.PublisherID != 0 || v.SignatureStatus != SigUnsigned {
		t.Fatalf("preview = %+v, err=%v", v, err)
	}
	v, err := ts.Verify(ctx, db.Gorm, firstParty)
	if err != nil {
		t.Fatal(err)
	}
	if v.Trust != TrustOfficial || v.PublisherID == nil || *v.PublisherID == 0 || v.SignatureStatus != SigUnsigned {
		t.Fatalf("verification = %+v", v)
	}

	// Package carrying a legacy (even mismatched) signature.json installs identically.
	legacyFiles := pkgtest.Sign(pkgtest.Files(pkgtest.Guard("guard", "0.1.1", "sub2api")), "other-pub", pkgtest.NewKey("old-key"))
	legacyFiles["runtimes/linux-amd64/plugin"] = []byte("rebuilt")
	v2, err := ts.Verify(ctx, db.Gorm, open(pkgtest.Zip(legacyFiles)))
	if err != nil || v2.Trust != TrustOfficial || *v2.PublisherID != *v.PublisherID || v2.SignatureStatus != SigUnsigned {
		t.Fatalf("legacy signed = %+v, err=%v", v2, err)
	}

	// Third-party unsigned manual upload: auto-registered as verified.
	third := open(pkgtest.Build(pkgtest.Minimal("mini", "0.1.0", "acme"), pkgtest.Key{}))
	v3, err := ts.Verify(ctx, db.Gorm, third)
	if err != nil || v3.Trust != TrustVerified || v3.PublisherID == nil || *v3.PublisherID == 0 || v3.SignatureStatus != SigUnsigned {
		t.Fatalf("third-party manual upload = %+v, err=%v", v3, err)
	}

	// Revoked publisher row in the database is still refused.
	if _, err := db.SQL.ExecContext(ctx, `UPDATE publishers SET status = 'revoked' WHERE name = 'acme'`); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Verify(ctx, db.Gorm, third); core.AsError(err).Code != "permission_denied" {
		t.Fatalf("revoked publisher accepted: %v", err)
	}
}

// TestTrustConcurrentFirstRegistration: two plugins verifying for a new
// publisher at the same time must not trip the unique constraint; the second
// waits for the first and reuses its row.
func TestTrustConcurrentFirstRegistration(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	ts := NewTrustStore()
	verify := func(q *gorm.DB, version string) (*Verification, error) {
		p, err := Open(pkgtest.Build(pkgtest.Guard("guard", version, "sub2api"), pkgtest.Key{}), Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return ts.Verify(ctx, q, p)
	}

	first, err := testutil.Begin(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback()
	a, err := verify(first, "0.1.0")
	if err != nil {
		t.Fatal(err)
	}

	type result struct {
		v   *Verification
		err error
	}
	done := make(chan result, 1)
	go func() {
		second, err := testutil.Begin(ctx, db)
		if err != nil {
			done <- result{err: err}
			return
		}
		defer second.Rollback()
		v, err := verify(second, "0.1.1")
		if err == nil {
			err = second.Commit().Error
		}
		done <- result{v, err}
	}()
	time.Sleep(200 * time.Millisecond)
	if err := first.Commit().Error; err != nil {
		t.Fatal(err)
	}
	b := <-done
	if b.err != nil {
		t.Fatalf("concurrent registration: %v", b.err)
	}
	if *b.v.PublisherID != *a.PublisherID || b.v.Trust != TrustOfficial {
		t.Fatalf("second verification = %+v, first publisher %d", b.v, *a.PublisherID)
	}
}
