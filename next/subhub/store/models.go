package store

import (
	"errors"
	"time"
)

const (
	StatusActive      = "active"
	StatusError       = "error"
	StatusAuthExpired = "auth_expired"
	StatusRateLimited = "rate_limited"
	StatusRevoked     = "revoked"

	RoleAdmin  = "admin"
	RoleViewer = "viewer"
)

var (
	ErrNotFound           = errors.New("store: record not found")
	ErrInvalidCredentials = errors.New("store: invalid credentials")
	ErrUserDisabled       = errors.New("store: user disabled")
	ErrInvalidInput       = errors.New("store: invalid input")
	ErrDuplicate          = errors.New("store: duplicate record")
)

// SchemaMigration tracks applied SQL migrations in the Hub schema.
type SchemaMigration struct {
	Version   string    `gorm:"column:version;primaryKey"`
	AppliedAt time.Time `gorm:"column:applied_at"`
}

func (SchemaMigration) TableName() string { return "schema_migrations" }

// User represents a console administrator or viewer account.
type User struct {
	ID           int64     `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	Username     string    `gorm:"column:username" json:"username"`
	PasswordHash string    `gorm:"column:password_hash" json:"-"`
	Role         string    `gorm:"column:role" json:"role"`
	Status       string    `gorm:"column:status" json:"status"`
	CreatedAt    time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt    time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (User) TableName() string { return "users" }

// CasbinRule is one policy or grouping row in casbin_rule.
type CasbinRule struct {
	ID    int64  `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	Ptype string `gorm:"column:ptype" json:"ptype"`
	V0    string `gorm:"column:v0" json:"v0"`
	V1    string `gorm:"column:v1" json:"v1"`
	V2    string `gorm:"column:v2" json:"v2"`
	V3    string `gorm:"column:v3" json:"v3"`
	V4    string `gorm:"column:v4" json:"v4"`
	V5    string `gorm:"column:v5" json:"v5"`
}

func (CasbinRule) TableName() string { return "casbin_rule" }

// BaseAccount holds the 16 columns every Hub's accounts table has. A Hub embeds it in its own model and gives that
// model a TableName; BaseStore finds the table through HubIdentity.AccountTable.
type BaseAccount struct {
	ID             int64      `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	Name           string     `gorm:"column:name" json:"name"`
	AuthType       string     `gorm:"column:auth_type" json:"auth_type"`
	Email          string     `gorm:"column:email" json:"email"`
	CredentialsEnc []byte     `gorm:"column:credentials_enc" json:"-"`
	ProxyEnc       []byte     `gorm:"column:proxy_enc" json:"-"`
	ProxyDisplay   string     `gorm:"column:proxy_display" json:"proxy_display"`
	TokenExpiresAt *time.Time `gorm:"column:token_expires_at" json:"token_expires_at,omitempty"`
	Status         string     `gorm:"column:status" json:"status"`
	StatusReason   string     `gorm:"column:status_reason" json:"status_reason"`
	TotalRequests  int64      `gorm:"column:total_requests" json:"total_requests"`
	LastUsedAt     *time.Time `gorm:"column:last_used_at" json:"last_used_at,omitempty"`
	LastError      string     `gorm:"column:last_error" json:"last_error"`
	LastErrorAt    *time.Time `gorm:"column:last_error_at" json:"last_error_at,omitempty"`
	CreatedAt      time.Time  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt      time.Time  `gorm:"column:updated_at" json:"updated_at"`
}

// APIKey represents a row in api_keys ("admin" or "account").
type APIKey struct {
	ID         int64      `gorm:"column:id;primaryKey;autoIncrement"`
	Name       string     `gorm:"column:name"`
	Kind       string     `gorm:"column:kind"`
	AccountID  *int64     `gorm:"column:account_id"`
	KeyPrefix  string     `gorm:"column:key_prefix"`
	KeyHash    string     `gorm:"column:key_hash"`
	KeyEnc     []byte     `gorm:"column:key_enc"`
	Status     string     `gorm:"column:status"`
	LastUsedAt *time.Time `gorm:"column:last_used_at"`
	CreatedAt  time.Time  `gorm:"column:created_at"`
	UpdatedAt  time.Time  `gorm:"column:updated_at"`
}

func (APIKey) TableName() string { return "api_keys" }

// HubSettings stores singleton global settings (id = 1).
type HubSettings struct {
	ID           int       `gorm:"column:id;primaryKey"`
	SettingsJSON string    `gorm:"column:settings_json;type:jsonb"`
	UpdatedAt    time.Time `gorm:"column:updated_at"`
}

func (HubSettings) TableName() string { return "hub_settings" }

// APIKeyView is the redacted view of an API key row.
type APIKeyView struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Kind       string     `json:"kind"`
	AccountID  *int64     `json:"account_id,omitempty"`
	KeyPrefix  string     `json:"key_prefix"`
	Status     string     `json:"status"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// ResolvedAPIKey represents an authenticated active API key resolved from storage.
type ResolvedAPIKey struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	AccountID int64  `json:"account_id,omitempty"`
	KeyPrefix string `json:"key_prefix"`
	KeyHash   string `json:"key_hash"`
	Status    string `json:"status"`
}

// AccountStats holds the counters every Hub overview shows.
type AccountStats struct {
	TotalAccounts int64            `json:"total_accounts"`
	ByStatus      map[string]int64 `json:"by_status"`
	TotalRequests int64            `json:"total_requests"`
	AdminAPIKeys  int64            `json:"admin_api_keys"`
}
