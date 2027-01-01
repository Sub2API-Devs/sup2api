package apikey

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// updateMine edits the owner's key: its name, expiry and IP allowlist, its
// status (active | disabled), its group (one the owner may use), its caps,
// and resets the quota it used. The key's cached authentication is dropped
// on every node, so the next call already sees the change.
func (s *Service) updateMine(c *gin.Context) {
	ctx := audit.Context(c)
	uid, _ := core.UserID(ctx)
	id, ok := httpapi.PathID(c, "id")
	if !ok {
		return
	}
	in, ok := bindUpdate(ctx, c)
	if !ok {
		return
	}
	var hash string
	err := s.db.Tx(ctx, func(tx *gorm.DB) error {
		var err error
		hash, err = in.apply(ctx, tx, id, uid)
		return err
	})
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	s.invalidateKeys(ctx, hash)
	k, err := s.ownKey(ctx, id, uid)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.OK(c, k)
}

// bindUpdate reads and normalizes the body of PATCH /me/api-keys/:id;
// false when it has answered the request with the error.
func bindUpdate(ctx context.Context, c *gin.Context) (*keyUpdate, bool) {
	var in keyUpdate
	if !httpapi.BindJSON(c, &in) {
		return nil, false
	}
	if err := in.normalize(ctx); err != nil {
		httpapi.Fail(c, err)
		return nil, false
	}
	return &in, true
}

// apply writes the update to the key id of uid, in a group uid may use,
// audits it and returns the key's hash.
func (u *keyUpdate) apply(ctx context.Context, tx *gorm.DB, id, uid int64) (string, error) {
	if u.GroupID != nil {
		if err := requireGroup(ctx, tx, uid, *u.GroupID); err != nil {
			return "", err
		}
	}
	hash, err := updateOwned(ctx, tx, id, uid, u.changes())
	if err != nil {
		return "", err
	}
	return hash, audit.Audit(ctx, tx, uid, "apikey.update", "apikey", strconv.FormatInt(id, 10), u)
}

// keyUpdate is the body of PATCH /me/api-keys/:id (absent fields stay) and
// its audit detail. expires_at null removes the expiry.
type keyUpdate struct {
	Name        *string          `json:"name,omitempty"`
	ExpiresAt   json.RawMessage  `json:"expires_at,omitempty"`
	AllowedIPs  *[]string        `json:"allowed_ips,omitempty"`
	Status      *string          `json:"status,omitempty"`
	GroupID     *int64           `json:"group_id,omitempty"`
	RPM         *int             `json:"rpm_limit,omitempty"`
	TPM         *int64           `json:"tpm_limit,omitempty"`
	Concurrency *int             `json:"max_concurrency,omitempty"`
	QuotaLimit  *decimal.Decimal `json:"quota_limit,omitempty"`
	// ResetQuota sets quota_used back to 0.
	ResetQuota bool `json:"reset_quota,omitempty"`

	expiry *time.Time // ExpiresAt decoded
}

// changes are the columns the update writes: the fields present, quota_used
// back to 0 on ResetQuota, and expires_at (NULL included) when given.
func (u *keyUpdate) changes() map[string]any {
	set := map[string]any{}
	store.SetIf(set, "status", u.Status)
	store.SetIf(set, "group_id", u.GroupID)
	store.SetIf(set, "rpm_limit", u.RPM)
	store.SetIf(set, "tpm_limit", u.TPM)
	store.SetIf(set, "max_concurrency", u.Concurrency)
	store.SetIf(set, "quota_limit", u.QuotaLimit)
	if u.ResetQuota {
		set["quota_used"] = decimal.Zero
	}
	store.SetIf(set, "name", u.Name)
	if u.AllowedIPs != nil {
		set["allowed_ips"] = store.Strings(*u.AllowedIPs)
	}
	if u.ExpiresAt != nil {
		set["expires_at"] = u.expiry
	}
	return set
}

// updateOwned writes set to the owner's live key id and returns the key's
// hash; notFound when there is no such key.
func updateOwned(ctx context.Context, q *gorm.DB, id, ownerID int64, set map[string]any) (string, error) {
	var k model.APIKey
	res := ownedUpdate(store.G(ctx, q), &k, id, ownerID, set)
	switch {
	case res.Error != nil:
		return "", res.Error
	case res.RowsAffected == 0:
		return "", notFound(ctx)
	}
	return k.KeyHash, nil
}

// ownedUpdate writes set to the owner's live key id, returning its hash into
// k.
func ownedUpdate(db *gorm.DB, k *model.APIKey, id, ownerID int64, set map[string]any) *gorm.DB {
	return owned(db, id, ownerID).Model(k).Clauses(clause.Returning{Columns: []clause.Column{{Name: "key_hash"}}}).Updates(set)
}

// normalize checks the fields given and puts the name and allowlist in their
// stored form.
func (u *keyUpdate) normalize(ctx context.Context) error {
	if reflect.ValueOf(*u).IsZero() {
		return core.ErrInvalidArgument.WithMessage(t(ctx, "nothing to update", "没有要修改的内容"))
	}
	if u.Name != nil {
		name, err := validName(ctx, *u.Name)
		if err != nil {
			return err
		}
		u.Name = &name
	}
	if u.ExpiresAt != nil {
		if err := json.Unmarshal(u.ExpiresAt, &u.expiry); err != nil {
			return core.InvalidFields(core.FieldError{Field: "expires_at", Code: "invalid", Message: t(ctx, "expiry must be an RFC 3339 time or null", "过期时间须为 RFC 3339 时间或 null")})
		}
		if err := futureExpiry(ctx, u.expiry); err != nil {
			return err
		}
	}
	if u.AllowedIPs != nil {
		entries, err := normalizeAllowedIPs(ctx, *u.AllowedIPs)
		if err != nil {
			return err
		}
		u.AllowedIPs = &entries
	}
	if u.Status != nil && *u.Status != "active" && *u.Status != "disabled" {
		return core.InvalidFields(core.FieldError{Field: "status", Code: "invalid",
			Message: t(ctx, "status must be active or disabled", "状态只能是 active 或 disabled")})
	}
	return validCaps(ctx, core.KeyLimits{RPM: deref(u.RPM), TPM: deref(u.TPM), Concurrency: deref(u.Concurrency)}, deref(u.QuotaLimit))
}

func deref[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

// maxQuota bounds a key's quota in USD (numeric(20,8) holds 12 integer digits).
var maxQuota = decimal.NewFromInt(1_000_000_000)

// validCaps checks the caps and the quota (USD, at most 8 decimals).
func validCaps(ctx context.Context, l core.KeyLimits, quota decimal.Decimal) error {
	var bad []core.FieldError
	if quota.IsNegative() || quota.GreaterThan(maxQuota) || !quota.Equal(quota.Round(8)) {
		bad = append(bad, core.FieldError{Field: "quota_limit", Code: "invalid",
			Message: t(ctx, "must be between 0 (unlimited) and 1000000000 USD with at most 8 decimals", "须在 0（不限）到 1000000000 美元之间，最多 8 位小数")})
	}
	for _, c := range []struct {
		field  string
		v, max int64
	}{{"rpm_limit", int64(l.RPM), maxRPM}, {"tpm_limit", l.TPM, maxTPM}, {"max_concurrency", int64(l.Concurrency), maxConcurrency}} {
		if c.v < 0 || c.v > c.max {
			n := strconv.FormatInt(c.max, 10)
			bad = append(bad, core.FieldError{Field: c.field, Code: "invalid",
				Message: t(ctx, "must be between 0 (unlimited) and "+n, "须在 0（不限）到 "+n+" 之间")})
		}
	}
	if len(bad) > 0 {
		return core.InvalidFields(bad...)
	}
	return nil
}
