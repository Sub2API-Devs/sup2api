package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
)

var dummyBcryptHash []byte

func init() {
	h, err := bcrypt.GenerateFromPassword([]byte("codex-hub-dummy-timing-guard-password"), bcrypt.DefaultCost)
	if err != nil {
		panic("store: generate dummy bcrypt hash: " + err.Error())
	}
	dummyBcryptHash = h
}

// EnsureBootstrapAdmin ensures an initial admin user exists. When users already
// exist and password is empty, it returns nil without modifying existing accounts.
func (s *Store) EnsureBootstrapAdmin(ctx context.Context, username, password string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		username = config.DefaultAdminUsername
	}

	var existing User
	err := s.db.WithContext(ctx).Where("username = ?", username).First(&existing).Error
	if err == nil {
		return nil
	}
	if !gormpg.IsNoRows(err) {
		return fmt.Errorf("store: check bootstrap admin: %w", err)
	}

	if password == "" {
		var count int64
		if err := s.db.WithContext(ctx).Model(&User{}).Count(&count).Error; err != nil {
			return fmt.Errorf("store: count users: %w", err)
		}
		if count > 0 {
			return nil
		}
		return errors.New("store: admin password is required to bootstrap an empty database")
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("store: hash admin password: %w", err)
	}
	now := time.Now().UTC()
	user := User{
		Username:     username,
		PasswordHash: string(hash),
		Role:         RoleAdmin,
		Status:       StatusActive,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	return s.db.WithContext(ctx).
		Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "username"}}, DoNothing: true}).
		Create(&user).Error
}

// AuthenticateUser verifies username and password via constant-time bcrypt and returns
// a uniform ErrInvalidCredentials for missing, wrong-password, or disabled accounts.
func (s *Store) AuthenticateUser(ctx context.Context, username, password string) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
		return nil, ErrInvalidCredentials
	}
	var user User
	err := s.db.WithContext(ctx).Where("username = ?", username).First(&user).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
			return nil, ErrInvalidCredentials
		}
		return nil, fmt.Errorf("store: find user: %w", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}
	if !strings.EqualFold(strings.TrimSpace(user.Status), StatusActive) {
		return nil, ErrInvalidCredentials
	}
	return &user, nil
}

// GetUserByID fetches a console user by primary key.
func (s *Store) GetUserByID(ctx context.Context, id int64) (*User, error) {
	var user User
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&user).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get user %d: %w", id, err)
	}
	return &user, nil
}

// DefaultCasbinRules returns the default RBAC policy rows for codex-hub.
func DefaultCasbinRules() []CasbinRule {
	return []CasbinRule{
		{Ptype: "p", V0: "role:admin", V1: "*", V2: "*"},
		{Ptype: "p", V0: "role:viewer", V1: "overview", V2: "read"},
		{Ptype: "p", V0: "role:viewer", V1: "accounts", V2: "read"},
		{Ptype: "p", V0: "role:viewer", V1: "api_keys", V2: "read"},
		{Ptype: "p", V0: "role:viewer", V1: "settings", V2: "read"},
		{Ptype: "p", V0: "role:viewer", V1: "admin", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "overview", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "oauth", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "oauth", V2: "write"},
		{Ptype: "p", V0: "key_type:admin", V1: "accounts", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "accounts", V2: "write"},
		{Ptype: "p", V0: "key_type:admin", V1: "api_keys", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "api_keys", V2: "write"},
		{Ptype: "p", V0: "key_type:admin", V1: "settings", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "settings", V2: "write"},
		{Ptype: "p", V0: "key_type:account", V1: "dataplane", V2: "invoke"},
		{Ptype: "p", V0: "key_type:account", V1: "dataplane", V2: "read"},
		{Ptype: "p", V0: "key_type:account", V1: "dataplane", V2: "write"},
		{Ptype: "p", V0: "key_type:account", V1: "responses", V2: "*"},
		{Ptype: "p", V0: "key_type:account", V1: "images", V2: "*"},
		{Ptype: "p", V0: "key_type:account", V1: "account", V2: "read"},
		{Ptype: "p", V0: "key_type:account", V1: "account", V2: "write"},
	}
}

// EnsureDefaultCasbinPolicies idempotently seeds default RBAC rules into casbin_rule.
func (s *Store) EnsureDefaultCasbinPolicies(ctx context.Context) error {
	rules := DefaultCasbinRules()
	conflictCols := []clause.Column{
		{Name: "ptype"},
		{Name: "v0"},
		{Name: "v1"},
		{Name: "v2"},
		{Name: "v3"},
		{Name: "v4"},
		{Name: "v5"},
	}
	return s.db.WithContext(ctx).
		Clauses(clause.OnConflict{Columns: conflictCols, DoNothing: true}).
		Create(&rules).Error
}

// ListCasbinRules reads all rows from casbin_rule ordered by id.
func (s *Store) ListCasbinRules(ctx context.Context) ([]CasbinRule, error) {
	var rules []CasbinRule
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&rules).Error; err != nil {
		return nil, fmt.Errorf("store: list casbin rules: %w", err)
	}
	return rules, nil
}

// GetOverviewStats aggregates account and API key metrics for the dashboard.
func (s *Store) GetOverviewStats(ctx context.Context) (*OverviewStats, error) {
	type statusAgg struct {
		Status       string
		Count        int64
		Requests     int64
		ResetCredits int64
	}
	var statusRows []statusAgg
	err := s.db.WithContext(ctx).
		Model(&GPTAccount{}).
		Select("status, COUNT(*) AS count, COALESCE(SUM(total_requests), 0) AS requests, COALESCE(SUM(reset_credits_available), 0) AS reset_credits").
		Group("status").
		Scan(&statusRows).Error
	if err != nil {
		return nil, fmt.Errorf("store: aggregate account status: %w", err)
	}

	type planAgg struct {
		PlanType string
		Count    int64
	}
	var planRows []planAgg
	err = s.db.WithContext(ctx).
		Model(&GPTAccount{}).
		Select("plan_type, COUNT(*) AS count").
		Group("plan_type").
		Scan(&planRows).Error
	if err != nil {
		return nil, fmt.Errorf("store: aggregate account plans: %w", err)
	}

	var adminKeys int64
	err = s.db.WithContext(ctx).
		Model(&APIKey{}).
		Where("kind = ? AND status = ?", crypto.KeyKindAdmin, StatusActive).
		Count(&adminKeys).Error
	if err != nil {
		return nil, fmt.Errorf("store: count admin keys: %w", err)
	}

	stats := &OverviewStats{
		ByStatus:     make(map[string]int64, len(statusRows)),
		ByPlanType:   make(map[string]int64, len(planRows)),
		AdminAPIKeys: adminKeys,
	}
	for _, r := range statusRows {
		stats.TotalAccounts += r.Count
		stats.TotalRequests += r.Requests
		stats.TotalResetCredits += r.ResetCredits
		stats.ByStatus[r.Status] = r.Count
		switch r.Status {
		case StatusActive:
			stats.ActiveAccounts += r.Count
		case StatusRateLimited:
			stats.RateLimitedAccounts += r.Count
		case StatusAuthExpired:
			stats.AuthExpiredAccounts += r.Count
		case StatusError:
			stats.ErrorAccounts += r.Count
		case StatusDisabled:
			stats.DisabledAccounts += r.Count
		}
	}
	for _, p := range planRows {
		stats.ByPlanType[cmp.Or(p.PlanType, "unknown")] += p.Count
	}
	return stats, nil
}

// GetHubSettings returns the singleton JSON settings document, or "{}" if unset.
func (s *Store) GetHubSettings(ctx context.Context) ([]byte, error) {
	var row HubSettings
	err := s.db.WithContext(ctx).Where("id = ?", 1).First(&row).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return []byte("{}"), nil
		}
		return nil, fmt.Errorf("store: get hub settings: %w", err)
	}
	if strings.TrimSpace(row.SettingsJSON) == "" {
		return []byte("{}"), nil
	}
	return []byte(row.SettingsJSON), nil
}

// SaveHubSettings validates and upserts the singleton JSON settings document (id = 1).
func (s *Store) SaveHubSettings(ctx context.Context, rawJSON []byte) error {
	trimmed := bytes.TrimSpace(rawJSON)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	if !json.Valid(trimmed) || trimmed[0] != '{' {
		return fmt.Errorf("%w: settings_json must be a valid JSON object", ErrInvalidInput)
	}
	row := HubSettings{
		ID:           1,
		SettingsJSON: string(trimmed),
		UpdatedAt:    time.Now().UTC(),
	}
	return s.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoUpdates: clause.AssignmentColumns([]string{"settings_json", "updated_at"}),
		}).
		Create(&row).Error
}
