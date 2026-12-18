// Package site serves the site settings (CONTRACTS §171): the name and the
// logo the console shows in its sidebar, on the sign-in page, in the tab
// title and as the favicon. They are the "site" row of the settings table,
// read through a snapshot.Value; a save drops it on this node and
// broadcasts config:changed {"key":"settings.site"}, which drops it on the
// others.
package site

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/perm"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/snapshot"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// SettingsKey is the settings row; config:changed names it as configKey. It
// is not a plugin-visible section (CONTRACTS §107): saves are audited and
// broadcast, without settings.changed.
const (
	SettingsKey = "site"
	configKey   = "settings." + SettingsKey
)

// MaxNameRunes is the longest site name, in runes.
const MaxNameRunes = 64

// cacheTTL bounds how stale the settings get on a node that missed the
// config:changed broadcast.
const cacheTTL = time.Minute

// LogoPath is the public route of the logo image.
const LogoPath = httpapi.APIPrefix + "/site/logo"

// Settings is the "site" row of the settings table.
type Settings struct {
	// Name is the site name; "" shows the default.
	Name string `json:"name"`
	// Logo is the uploaded image; nil shows the default.
	Logo *Logo `json:"logo,omitempty"`
}

// Logo is an uploaded image, stored with its detected type.
type Logo struct {
	ContentType string `json:"content_type"`
	Data        []byte `json:"data"` // base64 in the row
	ETag        string `json:"etag"` // first 16 hex digits of sha256(Data)
}

// newLogo is the logo of data, whose type was detected as contentType.
func newLogo(contentType string, data []byte) *Logo {
	sum := sha256.Sum256(data)
	return &Logo{ContentType: contentType, Data: data, ETag: hex.EncodeToString(sum[:])[:16]}
}

// View is what every site route answers.
type View struct {
	Name    string  `json:"name"`
	LogoURL *string `json:"logo_url"`
}

func (v Settings) view() View {
	out := View{Name: v.Name}
	if v.Logo != nil {
		u := LogoPath + "?v=" + v.Logo.ETag
		out.LogoURL = &u
	}
	return out
}

// Service serves the site routes.
type Service struct {
	db   *store.DB
	bus  core.Bus
	snap *snapshot.Value[Settings]

	unsubscribe func()
}

// New wires the service; bus may be nil (single node, tests).
func New(db *store.DB, bus core.Bus) *Service {
	s := &Service{db: db, bus: bus}
	s.snap = snapshot.New("site settings", cacheTTL, func(ctx context.Context) (Settings, error) {
		return load(ctx, s.db.Gorm)
	})
	if bus != nil {
		s.unsubscribe = bus.Subscribe(core.ChannelConfigChanged, func(payload []byte) {
			var msg struct{ Key string }
			if json.Unmarshal(payload, &msg) == nil && msg.Key == configKey {
				s.snap.Invalidate()
			}
		})
	}
	return s
}

// Close drops the config:changed subscription.
func (s *Service) Close(context.Context) {
	if s.unsubscribe != nil {
		s.unsubscribe()
	}
}

// RegisterRoutes mounts the public reads (the sign-in page shows the site
// too) and the settings routes.
func (s *Service) RegisterRoutes(r *httpapi.Router) {
	r.Public("GET", "/site", s.get)
	r.Public("GET", "/site/logo", s.logo)
	r.Perm("GET", "/settings/site", perm.SettingsRead, s.get)
	r.Perm("PUT", "/settings/site", perm.SettingsManage, s.putName)
	r.Perm("PUT", "/settings/site/logo", perm.SettingsManage, s.putLogo)
	r.Perm("DELETE", "/settings/site/logo", perm.SettingsManage, s.deleteLogo)
}

// load reads the row; a missing row is the defaults.
func load(ctx context.Context, q *gorm.DB) (Settings, error) {
	raw, err := store.SettingValue(store.G(ctx, q), SettingsKey)
	if store.IsNoRows(err) {
		return Settings{}, nil
	}
	if err != nil {
		return Settings{}, err
	}
	var v Settings
	return v, json.Unmarshal(raw, &v)
}

func (s *Service) get(c *gin.Context) {
	v, err := s.snap.Get(c.Request.Context())
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.NoStore(c)
	httpapi.OK(c, v.view())
}

// NormalizeName trims name and checks it: at most MaxNameRunes runes, no
// control characters. "" restores the default.
func NormalizeName(ctx context.Context, name string) (string, *core.FieldError) {
	name = strings.TrimSpace(name)
	switch {
	case utf8.RuneCountInString(name) > MaxNameRunes:
		return "", &core.FieldError{Field: "name", Code: "too_long", Message: core.Text(ctx,
			"must be at most 64 characters", "最多 64 个字符")}
	case strings.ContainsFunc(name, unicode.IsControl):
		return "", &core.FieldError{Field: "name", Code: "invalid", Message: core.Text(ctx,
			"must not contain control characters", "不能包含控制字符")}
	}
	return name, nil
}

func (s *Service) putName(c *gin.Context) {
	ctx := c.Request.Context()
	var in struct {
		Name *string `json:"name"`
	}
	if !httpapi.BindJSON(c, &in) {
		return
	}
	if in.Name == nil {
		httpapi.Fail(c, core.InvalidFields(core.FieldError{Field: "name", Code: "required",
			Message: core.Text(ctx, "is required (\"\" restores the default)", "必填（空字符串恢复默认）")}))
		return
	}
	name, fe := NormalizeName(ctx, *in.Name)
	if fe != nil {
		httpapi.Fail(c, core.InvalidFields(*fe))
		return
	}
	s.save(c, "settings.site.update", map[string]any{"name": name}, func(v *Settings) { v.Name = name })
}

func (s *Service) deleteLogo(c *gin.Context) {
	s.save(c, "settings.site.logo.delete", nil, func(v *Settings) { v.Logo = nil })
}

// save applies change to the row under its lock, audits action with detail
// in the same transaction, then drops the cached settings here and on the
// other nodes and answers the saved view.
func (s *Service) save(c *gin.Context, action string, detail any, change func(*Settings)) {
	ctx := c.Request.Context()
	uid, _ := core.UserID(ctx)
	var by *int64
	if uid > 0 {
		by = &uid
	}
	var saved Settings
	if err := s.db.Tx(ctx, func(tx *gorm.DB) error {
		if _, err := store.UpdateSettingJSONTx(ctx, tx, SettingsKey, by, func(raw json.RawMessage) (json.RawMessage, error) {
			saved = Settings{}
			if err := json.Unmarshal(raw, &saved); err != nil {
				return nil, err
			}
			change(&saved)
			return json.Marshal(saved)
		}); err != nil {
			return err
		}
		return audit.Audit(ctx, tx, uid, action, "settings", SettingsKey, detail)
	}); err != nil {
		httpapi.Fail(c, err)
		return
	}
	s.changed(ctx)
	httpapi.OK(c, saved.view())
}

// changed drops the cached settings on this node, then on the others.
func (s *Service) changed(ctx context.Context) {
	s.snap.Invalidate()
	if s.bus == nil {
		return
	}
	payload, _ := json.Marshal(map[string]string{"key": configKey})
	if err := s.bus.Publish(context.WithoutCancel(ctx), core.ChannelConfigChanged, payload); err != nil {
		slog.WarnContext(ctx, "site: publish config:changed", "err", err)
	}
}
