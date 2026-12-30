package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/snapshot"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// StickySettings is the "sticky" row of the settings table.
type StickySettings struct {
	Enabled               bool `json:"enabled"`
	DefaultTTLSeconds     int  `json:"default_ttl_seconds"`
	KeepOnAccountDisabled bool `json:"keep_on_account_disabled"`
}

func defaultStickySettings() StickySettings {
	return StickySettings{Enabled: true, DefaultTTLSeconds: 3600}
}

type settingsSnapshot struct {
	gateway          GatewaySettings
	sticky           StickySettings
	autoDisable      AutoDisableSettings
	scheduling       SchedulingSettings
	failurePolicy    *FailurePolicy
	failurePolicyErr error
}

// settingsSnapshotKeys are the settings rows of a settingsSnapshot.
var settingsSnapshotKeys = []string{failurePolicyKey, settingsKeyGateway, settingsKeySticky, settingsKeyAutoDisable, settingsKeyScheduling}

func defaultSettingsSnapshot() settingsSnapshot {
	return settingsSnapshot{gateway: defaultGatewaySettings(), sticky: defaultStickySettings(),
		autoDisable: defaultAutoDisableSettings(), scheduling: defaultSchedulingSettings()}
}

// settingsCache holds the gateway, sticky, auto-disable, scheduling and
// failure policy rows, read in one statement (snapshot.Value: refreshed in
// the background past settingsTTL; the config:changed broadcast invalidates
// it, and the next request waits for a new read).
type settingsCache struct {
	snap *snapshot.Value[settingsSnapshot]
	mu   sync.Mutex
	// override replaces the DB in tests.
	override *settingsSnapshot
}

func newSettingsCache(db *store.DB) *settingsCache {
	return &settingsCache{snap: snapshot.New("gateway settings", settingsTTL, func(ctx context.Context) (settingsSnapshot, error) {
		if db == nil {
			return defaultSettingsSnapshot(), nil
		}
		return loadSettingsSnapshot(ctx, db.Gorm)
	})}
}

func (c *settingsCache) invalidate() { c.snap.Invalidate() }

// get returns the snapshot. Before any read succeeded, a failed one serves
// the defaults of the rows it did not read, with failurePolicyErr when the
// failure policy is among them (the request then fails with 503).
func (c *settingsCache) get(ctx context.Context) settingsSnapshot {
	c.mu.Lock()
	o := c.override
	c.mu.Unlock()
	if o != nil {
		s := *o
		s.gateway, s.scheduling = s.gateway.normalized(), s.scheduling.normalized()
		return s
	}
	s, err := c.snap.Get(ctx)
	if err != nil && ctx.Err() != nil { // the caller left before the first read ended
		s = defaultSettingsSnapshot()
		s.failurePolicyErr = err
	}
	return s
}

// loadSettingsSnapshot reads the rows in one statement. When a row cannot
// be read or decoded it returns the error with the defaults of that row and
// the rows after it.
func loadSettingsSnapshot(ctx context.Context, q *gorm.DB) (settingsSnapshot, error) {
	s := defaultSettingsSnapshot()
	rows, err := settingValues(ctx, q, settingsSnapshotKeys)
	if err == nil {
		s.failurePolicy, err = decodeFailurePolicy(ctx, rows[failurePolicyKey])
	}
	if err != nil {
		s.failurePolicyErr = err
		return s, err
	}
	gw, err := decodeGatewaySettings(rows[settingsKeyGateway])
	if err != nil {
		return s, err
	}
	s.gateway = gw.normalized()
	if s.sticky, err = decodeStickySettings(rows[settingsKeySticky]); err != nil {
		return s, err
	}
	if s.autoDisable, err = decodeAutoDisableSettings(rows[settingsKeyAutoDisable]); err != nil {
		return s, err
	}
	s.scheduling, err = decodeSchedulingSettings(rows[settingsKeyScheduling])
	return s, err
}

// settingValues reads the documents of the settings rows keys in one
// statement; a key without a row is absent.
func settingValues(ctx context.Context, q *gorm.DB, keys []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(keys))
	err := store.EachRow(store.G(ctx, q).Model(&model.Setting{}).Select("key, value").Where("key = ANY(?)", store.Strings(keys)), func(rows *sql.Rows) error {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return err
		}
		out[key] = raw
		return nil
	})
	return out, err
}

// settingValue reads the document of settings row key, nil when there is no
// row (the column is NOT NULL): one row read through Row.
func settingValue(ctx context.Context, q *gorm.DB, key string) ([]byte, error) {
	var raw []byte
	err := store.G(ctx, q).Model(&model.Setting{}).Select("value").Where("key = ?", key).Row().Scan(&raw)
	if store.IsNoRows(err) {
		return nil, nil
	}
	return raw, err
}

// loadSetting reads settings row key and decodes it; a failed read returns
// the decoded defaults with the error.
func loadSetting[T any](ctx context.Context, q *gorm.DB, key string, decode func([]byte) (T, error)) (T, error) {
	raw, err := settingValue(ctx, q, key)
	if err != nil {
		v, _ := decode(nil)
		return v, err
	}
	return decode(raw)
}

// loadSettingsRow reads settings row key over the defaults in into.
func loadSettingsRow(ctx context.Context, q *gorm.DB, key string, into any) error {
	raw, err := settingValue(ctx, q, key)
	if err != nil {
		return err
	}
	return decodeSetting(raw, into)
}

// decodeSetting decodes the document raw (nil: no row) over the defaults in
// into: fields absent from it keep them.
func decodeSetting(raw []byte, into any) error {
	if raw == nil {
		return nil
	}
	return json.Unmarshal(raw, into)
}

func decodeGatewaySettings(raw []byte) (GatewaySettings, error) {
	v := defaultGatewaySettings()
	err := decodeSetting(raw, &v)
	return v, err
}

func decodeStickySettings(raw []byte) (StickySettings, error) {
	v := defaultStickySettings()
	err := decodeSetting(raw, &v)
	if v.DefaultTTLSeconds <= 0 {
		v.DefaultTTLSeconds = defaultStickySettings().DefaultTTLSeconds
	}
	return v, err
}

func loadGatewaySettings(ctx context.Context, q *gorm.DB) (GatewaySettings, error) {
	return loadSetting(ctx, q, settingsKeyGateway, decodeGatewaySettings)
}

func loadStickySettings(ctx context.Context, q *gorm.DB) (StickySettings, error) {
	return loadSetting(ctx, q, settingsKeySticky, decodeStickySettings)
}
