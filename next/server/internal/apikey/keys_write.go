package apikey

import (
	"context"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

func validName(ctx context.Context, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return "", core.InvalidFields(core.FieldError{Field: "name", Code: "invalid",
			Message: t(ctx, "name must be 1-100 characters", "名称长度须为 1-100 个字符")})
	}
	return name, nil
}

func futureExpiry(ctx context.Context, at *time.Time) error {
	if at != nil && !at.After(time.Now()) {
		return core.InvalidFields(core.FieldError{Field: "expires_at", Code: "invalid",
			Message: t(ctx, "expiry must be in the future", "过期时间必须晚于当前时间")})
	}
	return nil
}

// keyCreate is the body of POST /me/api-keys.
type keyCreate struct {
	Name       string     `json:"name"`
	GroupID    int64      `json:"group_id"`
	ExpiresAt  *time.Time `json:"expires_at"`
	AllowedIPs []string   `json:"allowed_ips"`
	core.KeyLimits
	QuotaLimit decimal.Decimal `json:"quota_limit"`
}

func (s *Service) createMine(c *gin.Context) {
	httpapi.NoStore(c)
	ctx := c.Request.Context()
	uid, _ := core.UserID(ctx)
	var in keyCreate
	if !httpapi.BindJSON(c, &in) {
		return
	}
	k, raw, err := in.newKey(ctx, uid)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	if err := s.db.Tx(ctx, func(tx *gorm.DB) error { return s.insertKey(ctx, tx, k, raw) }); err != nil {
		httpapi.Fail(c, err)
		return
	}
	// A miss of the new hash may be cached (missTTL): the key works at once.
	s.invalidateKeys(ctx, k.KeyHash)
	out, err := s.ownKey(ctx, k.ID, uid)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	out.Key = raw
	httpapi.Created(c, out)
}

// newKey checks the body and generates the key: its row for the owner uid
// and the raw key.
func (in *keyCreate) newKey(ctx context.Context, uid int64) (*model.APIKey, string, error) {
	name, allowedIPs, err := in.check(ctx)
	if err != nil {
		return nil, "", err
	}
	raw, err := generateKey()
	if err != nil {
		return nil, "", err
	}
	return &model.APIKey{UserID: uid, GroupID: &in.GroupID, Name: name, KeyPrefix: raw[:displayPrefix], KeyHash: HashKey(raw),
		ExpiresAt: in.ExpiresAt, AllowedIPs: allowedIPs, RpmLimit: in.RPM, TpmLimit: in.TPM,
		MaxConcurrency: in.Concurrency, QuotaLimit: in.QuotaLimit}, raw, nil
}

// check validates a new key's caps, name, expiry and IP allowlist, and
// returns the name and the allowlist to store.
func (in *keyCreate) check(ctx context.Context) (string, []string, error) {
	if err := validCaps(ctx, in.KeyLimits, in.QuotaLimit); err != nil {
		return "", nil, err
	}
	name, err := validName(ctx, in.Name)
	if err != nil {
		return "", nil, err
	}
	if err := futureExpiry(ctx, in.ExpiresAt); err != nil {
		return "", nil, err
	}
	allowedIPs, err := normalizeAllowedIPs(ctx, in.AllowedIPs)
	return name, allowedIPs, err
}

// insertKey writes the new key k of raw in its group, which the owner must
// be able to use, and seals raw for reveal when a cipher is set.
func (s *Service) insertKey(ctx context.Context, tx *gorm.DB, k *model.APIKey, raw string) error {
	if err := requireGroup(ctx, tx, k.UserID, *k.GroupID); err != nil {
		return err
	}
	// The caps and allowed_ips have database defaults: GORM leaves them
	// out of the INSERT when zero, and those defaults (0, '{}') are the
	// zero values.
	g := store.G(ctx, tx)
	if err := g.Create(k).Error; err != nil {
		return err
	}
	if s.Cipher == nil {
		return nil
	}
	sealed, err := s.Cipher.Encrypt([]byte(raw), []byte("apikey:"+strconv.FormatInt(k.ID, 10)))
	if err != nil {
		return err
	}
	return g.Model(&model.APIKey{}).Where("id = ?", k.ID).Update("key_cipher", sealed).Error
}

// ownKey is the owner's view of the key id: without the owner's email.
func (s *Service) ownKey(ctx context.Context, id, ownerID int64) (*APIKey, error) {
	k, err := s.loadKey(ctx, id, ownerID)
	if err != nil {
		return nil, err
	}
	k.UserEmail = ""
	return k, nil
}

func (s *Service) softDelete(ctx context.Context, id int64, ownerID int64) error {
	hash, err := updateOwned(ctx, s.db.Gorm, id, ownerID, map[string]any{"deleted_at": gorm.Expr("now()")})
	if err != nil {
		return err
	}
	s.invalidateKeys(ctx, hash)
	return nil
}

func (s *Service) deleteMine(c *gin.Context) {
	id, ok := httpapi.PathID(c, "id")
	if !ok {
		return
	}
	uid, _ := core.UserID(c.Request.Context())
	if err := s.softDelete(c.Request.Context(), id, uid); err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.NoContent(c)
}

// Upper bounds of the caps (0 = unlimited): far above any real use, they only
// keep the numbers sane.
const (
	maxRPM         = 1_000_000
	maxTPM         = 1_000_000_000_000
	maxConcurrency = 100_000
)
