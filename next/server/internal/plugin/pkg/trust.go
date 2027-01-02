package pkg

import (
	"context"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
)

// Trust levels.
const (
	TrustOfficial  = "official"
	TrustVerified  = "verified"
	TrustCommunity = "community"
	TrustUnsigned  = "unsigned"
)

// Signature statuses stored in plugin_versions.signature_status. Package
// signatures are no longer verified (0.3.38+): non-market installs record
// SigUnsigned ("unsigned") and market installs record SigIndexed ("indexed");
// SigValid and SigRevoked remain for historical rows.
const (
	SigValid    = "valid"
	SigUnsigned = "unsigned"
	SigRevoked  = "revoked"
)

// Verification is the outcome of publisher and trust resolution.
type Verification struct {
	Publisher       string `json:"publisher"`
	PublisherID     *int64 `json:"publisher_id,omitempty"`
	KeyID           string `json:"key_id,omitempty"`
	Trust           string `json:"trust"`
	SignatureStatus string `json:"signature_status"`
}

// TrustStore resolves publisher rows and trust levels for uploaded, built-in
// and market-indexed plugin packages without verifying package signatures.
type TrustStore struct{}

// NewTrustStore builds a TrustStore.
func NewTrustStore() *TrustStore {
	return &TrustStore{}
}

func revokedError(msg string) error {
	return core.ErrPermissionDenied.WithMessage(msg).WithDetails(map[string]any{"reason": "revoked"})
}

// Verify resolves publisher trust for a manual or built-in package inside an
// upload transaction, registering the publisher row if needed. The first-party
// publisher (sub2api) receives official trust; third-party manual uploads
// receive verified trust (gated by operator consent and grant permissions).
func (t *TrustStore) Verify(ctx context.Context, q *gorm.DB, p *Package) (*Verification, error) {
	return t.verify(ctx, q, p, true)
}

// VerifyReadOnly is Verify without writing to the database, for the install
// preview's read-only transaction: a publisher not registered yet gets ID 0.
func (t *TrustStore) VerifyReadOnly(ctx context.Context, q *gorm.DB, p *Package) (*Verification, error) {
	return t.verify(ctx, q, p, false)
}

func (t *TrustStore) verify(ctx context.Context, q *gorm.DB, p *Package, register bool) (*Verification, error) {
	name := p.Manifest.Publisher
	defaultTrust := TrustVerified
	if name == manifest.OfficialPublisher {
		defaultTrust = TrustOfficial
	}
	g := store.G(ctx, q)
	var (
		id    *int64
		trust string
		err   error
	)
	if register {
		id, trust, err = registerPublisher(g, name, defaultTrust)
	} else {
		id, trust, err = lookupPublisher(g, name, defaultTrust)
	}
	if err != nil {
		return nil, err
	}
	return &Verification{
		Publisher:       name,
		PublisherID:     id,
		Trust:           trust,
		SignatureStatus: SigUnsigned,
	}, nil
}

// registerPublisher ensures an active publishers row exists for name and
// returns its id and effective trust level. Concurrent first registrations
// tolerate conflicts via ON CONFLICT DO NOTHING; an existing non-official
// publisher row keeps its recorded trust_level, while the first-party
// publisher is promoted to official if needed.
func registerPublisher(g *gorm.DB, name, defaultTrust string) (*int64, string, error) {
	if err := g.Clauses(onConflictNothing("name")).Create(&model.Publisher{Name: name, TrustLevel: defaultTrust}).Error; err != nil {
		return nil, "", err
	}
	pub, err := activePublisher(g, name)
	if err != nil {
		return nil, "", err
	}
	if defaultTrust == TrustOfficial && pub.TrustLevel != TrustOfficial {
		if err := g.Model(&model.Publisher{}).Where("id = ?", pub.ID).Update("trust_level", TrustOfficial).Error; err != nil {
			return nil, "", err
		}
		pub.TrustLevel = TrustOfficial
	}
	return &pub.ID, pub.TrustLevel, nil
}

// lookupPublisher reads the active publishers row of name for a read-only
// preview; a publisher not registered yet gets id 0 and defaultTrust.
func lookupPublisher(g *gorm.DB, name, defaultTrust string) (*int64, string, error) {
	var id int64
	trust := defaultTrust
	pub, err := activePublisher(g, name)
	switch {
	case err == nil:
		id = pub.ID
		if defaultTrust == TrustOfficial {
			trust = TrustOfficial
		} else {
			trust = pub.TrustLevel
		}
	case !store.IsNoRows(err):
		return nil, "", err
	}
	return &id, trust, nil
}

// activePublisher reads the publisher name, failing with revokedError when its
// status is not active.
func activePublisher(g *gorm.DB, name string) (*model.Publisher, error) {
	var pub model.Publisher
	if err := g.Select("id", "trust_level", "status").Where("name = ?", name).Take(&pub).Error; err != nil {
		return nil, err
	}
	if core.ValueOr(pub.Status, "") != "active" {
		return nil, revokedError(fmt.Sprintf("publisher %q has been revoked", name))
	}
	return &pub, nil
}

// onConflictNothing skips an INSERT that conflicts on column.
func onConflictNothing(column string) clause.OnConflict {
	return clause.OnConflict{Columns: []clause.Column{{Name: column}}, DoNothing: true}
}

// CheckTrust enforces what a trust level may request: community and
// unsigned packages cannot ask for critical host permissions or native UI.
func CheckTrust(m *manifest.Manifest, trust string) error {
	if trust == TrustOfficial || trust == TrustVerified {
		return nil
	}
	var errs []core.FieldError
	for i, hp := range m.HostPermissions {
		if manifest.HostPermissionRisk[hp.ID] == manifest.RiskCritical {
			errs = append(errs, core.FieldError{
				Field: fmt.Sprintf("hostPermissions[%d]", i), Code: "trust_insufficient",
				Message: fmt.Sprintf("%s publishers cannot request critical permission %q", trust, hp.ID),
			})
		}
	}
	if m.UI != nil && m.UI.Native != nil {
		errs = append(errs, core.FieldError{Field: "ui.native", Code: "trust_insufficient",
			Message: fmt.Sprintf("%s publishers cannot ship native UI", trust)})
	}
	if len(errs) > 0 {
		return core.InvalidFields(errs...).WithMessage("publisher trust level does not allow the requested permissions")
	}
	return nil
}
