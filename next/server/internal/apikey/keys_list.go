package apikey

import (
	"context"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

func (s *Service) query(c *gin.Context, filter func(*gorm.DB) *gorm.DB, hideEmail bool) {
	ctx := c.Request.Context()
	page, size := httpapi.Pagination(c)
	g := store.G(ctx, s.db.Gorm)
	var total int64
	if err := keysWithOwner(g).Scopes(filter).Count(&total).Error; err != nil {
		httpapi.Fail(c, err)
		return
	}
	var rows []keyRow
	if err := keyView(g).Scopes(filter).Order("k.id DESC").Limit(size).Offset((page - 1) * size).Find(&rows).Error; err != nil {
		httpapi.Fail(c, err)
		return
	}
	items := make([]*APIKey, len(rows))
	for i := range rows {
		items[i] = rows[i].key()
		if hideEmail {
			items[i].UserEmail = ""
		}
	}
	if err := s.fill(ctx, items); err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.List(c, items, httpapi.Page{Page: page, PageSize: size, Total: total})
}

func (s *Service) listMine(c *gin.Context) {
	uid, _ := core.UserID(c.Request.Context())
	f, err := mineFilter(c, uid)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	s.query(c, f, true)
}

// keyStatusFilters are the conditions of the status= filter of GET
// /me/api-keys (CONTRACTS §92.1). They split the keys the way the console's
// status badge does: a key that is switched off is "disabled" even past its
// expiry, and "expired" is a key Authenticate rejects for its expiry alone.
var keyStatusFilters = map[string]string{
	"active":   "k.status = 'active' AND (k.expires_at IS NULL OR k.expires_at > now())",
	"disabled": "k.status <> 'active'",
	"expired":  "k.status = 'active' AND k.expires_at <= now()",
}

// mineFilter builds the WHERE clause of GET /me/api-keys over api_keys k:
// the caller's keys, narrowed by q (name or key prefix), status and
// group_id.
func mineFilter(c *gin.Context, userID int64) (func(*gorm.DB) *gorm.DB, error) {
	ctx := c.Request.Context()
	var f store.Conds
	f.And("k.deleted_at IS NULL AND k.user_id = ?", userID)
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		cond, args, err := searchCond(ctx, q)
		if err != nil {
			return nil, err
		}
		f.And(cond, args...)
	}
	if v := c.Query("status"); v != "" {
		cond, ok := keyStatusFilters[v]
		if !ok {
			return nil, core.InvalidFields(core.FieldError{Field: "status", Code: "invalid",
				Message: t(ctx, "status must be active, disabled or expired", "状态只能是 active、disabled 或 expired")})
		}
		f.And(cond)
	}
	if v := c.Query("group_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			return nil, core.InvalidFields(core.FieldError{Field: "group_id", Code: "invalid",
				Message: t(ctx, "group_id must be a positive integer", "group_id 须为正整数")})
		}
		f.And("k.group_id = ?", id)
	}
	return f.Scope(), nil
}

// searchCond is the condition of the search text q: the name, or for the
// start of a key also the key prefix.
func searchCond(ctx context.Context, q string) (string, []any, error) {
	// PostgreSQL takes neither as text.
	if !utf8.ValidString(q) || strings.ContainsRune(q, 0) {
		return "", nil, core.InvalidFields(core.FieldError{Field: "q", Code: "invalid",
			Message: t(ctx, "q must be valid UTF-8 text", "q 须为合法的 UTF-8 文本")})
	}
	cond, args := "k.name ILIKE ?", []any{"%" + store.Like(q) + "%"}
	if prefix := searchedPrefix(q); prefix != "" {
		cond, args = "(k.name ILIKE ? OR k.key_prefix ILIKE ?)", append(args, store.Like(prefix)+"%")
	}
	return cond, args, nil
}

// searchedPrefix is the key prefix the search text q asks for, or "" when q
// is not the start of a key: KeyPrefix or less starts every key, so it would
// filter nothing. A pasted key is found by the prefix stored of it: the
// console sends no more than that, so the key itself stays out of the URL.
func searchedPrefix(q string) string {
	if len(q) <= len(KeyPrefix) || !strings.EqualFold(q[:len(KeyPrefix)], KeyPrefix) {
		return ""
	}
	// A cut inside a character is not a key and would not be valid text.
	if len(q) > displayPrefix && utf8.RuneStart(q[displayPrefix]) {
		return q[:displayPrefix]
	}
	return q
}
