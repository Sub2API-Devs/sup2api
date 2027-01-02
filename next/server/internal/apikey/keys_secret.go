package apikey

import (
	"context"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

func (s *Service) revealMine(c *gin.Context) {
	uid, _ := core.UserID(c.Request.Context())
	s.reveal(c, uid)
}

func (s *Service) rotateMine(c *gin.Context) {
	uid, _ := core.UserID(c.Request.Context())
	s.rotate(c, uid)
}

func (s *Service) rotate(c *gin.Context, ownerID int64) {
	httpapi.NoStore(c)
	id, ok := httpapi.PathID(c, "id")
	if !ok {
		return
	}
	ctx := audit.Context(c)
	raw, sealed, err := s.sealedKey(id)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	var oldHash string
	err = s.db.Tx(ctx, func(tx *gorm.DB) error {
		var err error
		oldHash, err = rotateKey(ctx, tx, id, ownerID, raw, sealed)
		return err
	})
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	s.invalidateKeys(ctx, oldHash, HashKey(raw))
	k, err := s.ownKey(ctx, id, ownerID)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	k.Key = raw
	httpapi.OK(c, k)
}

// sealedKey generates a new raw key for the key id and seals it for reveal.
func (s *Service) sealedKey(id int64) (string, []byte, error) {
	if s.Cipher == nil {
		return "", nil, core.ErrUnavailable
	}
	raw, err := generateKey()
	if err != nil {
		return "", nil, err
	}
	sealed, err := s.Cipher.Encrypt([]byte(raw), []byte("apikey:"+strconv.FormatInt(id, 10)))
	return raw, sealed, err
}

// rotateKey replaces the locked key id of ownerID by raw and returns the
// hash it had.
func rotateKey(ctx context.Context, tx *gorm.DB, id, ownerID int64, raw string, sealed []byte) (string, error) {
	if err := store.RequireTx(tx); err != nil {
		return "", err
	}
	g := store.G(ctx, tx)
	var oldHash string
	if err := owned(g, id, ownerID).Select("key_hash").Clauses(store.ForUpdate()).Take(&oldHash).Error; err != nil {
		if store.IsNoRows(err) {
			return "", notFound(ctx)
		}
		return "", err
	}
	if err := g.Model(&model.APIKey{}).Where("id = ?", id).
		Updates(map[string]any{"key_hash": HashKey(raw), "key_prefix": raw[:displayPrefix], "key_cipher": sealed}).Error; err != nil {
		return "", err
	}
	uid, _ := core.UserID(ctx)
	return oldHash, audit.Audit(ctx, tx, uid, "apikey.rotate", "apikey", strconv.FormatInt(id, 10), nil)
}

// owned narrows api_keys to the owner's live key id.
func owned(db *gorm.DB, id, ownerID int64) *gorm.DB {
	return db.Model(&model.APIKey{}).Scopes(ownedKey("api_keys", id, ownerID))
}

// ownedKey narrows the api_keys rows named table (the table itself, or
// keyView's "k") to the owner's live key id.
func ownedKey(table string, id, ownerID int64) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where(table+".id = ? AND "+table+".user_id = ? AND "+table+".deleted_at IS NULL", id, ownerID)
	}
}

func (s *Service) reveal(c *gin.Context, ownerID int64) {
	httpapi.NoStore(c)
	id, ok := httpapi.PathID(c, "id")
	if !ok {
		return
	}
	ctx := audit.Context(c)
	raw, err := s.unseal(ctx, id, ownerID)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	uid, _ := core.UserID(ctx)
	if err := audit.Audit(ctx, s.db.Gorm, uid, "apikey.reveal", "apikey", strconv.FormatInt(id, 10), nil); err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.OK(c, gin.H{"key": string(raw)})
}

// unseal is the raw key id of ownerID, sealed when it was created or
// rotated.
func (s *Service) unseal(ctx context.Context, id, ownerID int64) ([]byte, error) {
	var k model.APIKey
	err := owned(store.G(ctx, s.db.Gorm), id, ownerID).Select("key_cipher").Take(&k).Error
	if store.IsNoRows(err) {
		return nil, notFound(ctx)
	}
	if err != nil {
		return nil, err
	}
	if len(k.KeyCipher) == 0 || s.Cipher == nil {
		return nil, core.ErrConflict.WithMessage(t(ctx, "This legacy key cannot be recovered. Create a new key to enable copying.", "此旧密钥无法恢复，请新建密钥以启用复制。"))
	}
	return s.Cipher.Decrypt(k.KeyCipher, []byte("apikey:"+strconv.FormatInt(id, 10)))
}
