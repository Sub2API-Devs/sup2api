package store

import (
	"errors"
	"time"
)

const (
	StatusActive      = "active"
	StatusDisabled    = "disabled"
	StatusError       = "error"
	StatusAuthExpired = "auth_expired"
	StatusRateLimited = "rate_limited"
	StatusRevoked     = "revoked"

	RoleAdmin  = "admin"
	RoleViewer = "viewer"

	AutoModeInherit = "inherit"
	AutoModeOn      = "on"
	AutoModeOff     = "off"
)

var (
	ErrNotFound           = errors.New("store: record not found")
	ErrInvalidCredentials = errors.New("store: invalid credentials")
	ErrUserDisabled       = errors.New("store: user disabled")
	ErrInvalidInput       = errors.New("store: invalid input")
	ErrDuplicate          = errors.New("store: duplicate record")
)

// SchemaMigration tracks applied SQL migrations in the codex_hub schema.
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

// AccountQuotaState groups rate-limit windows, reset-credit counters, and Credits balances.
type AccountQuotaState struct {
	Quota5hPercent        *float64   `gorm:"column:quota_5h_percent" json:"quota_5h_percent,omitempty"`
	Quota5hResetAt        *time.Time `gorm:"column:quota_5h_reset_at" json:"quota_5h_reset_at,omitempty"`
	Quota7dPercent        *float64   `gorm:"column:quota_7d_percent" json:"quota_7d_percent,omitempty"`
	Quota7dResetAt        *time.Time `gorm:"column:quota_7d_reset_at" json:"quota_7d_reset_at,omitempty"`
	ResetCreditsAvailable int        `gorm:"column:reset_credits_available" json:"reset_credits_available"`
	ResetCreditsUpdatedAt *time.Time `gorm:"column:reset_credits_updated_at" json:"reset_credits_updated_at,omitempty"`
	CreditsHasCredits     bool       `gorm:"column:credits_has_credits" json:"credits_has_credits"`
	CreditsUnlimited      bool       `gorm:"column:credits_unlimited" json:"credits_unlimited"`
	CreditsBalance        string     `gorm:"column:credits_balance" json:"credits_balance"`
}

// AccountAutomationState groups per-account automatic reset and Credits fallback settings.
type AccountAutomationState struct {
	AutoResetMode         string   `gorm:"column:auto_reset_mode" json:"auto_reset_mode"`
	AutoResetThresholdDir string   `gorm:"column:auto_reset_threshold_dir" json:"auto_reset_threshold_dir"`
	AutoResetDays         *float64 `gorm:"column:auto_reset_days" json:"auto_reset_days,omitempty"`
	AutoCreditsMode       string   `gorm:"column:auto_credits_mode" json:"auto_credits_mode"`
}

// GPTAccount represents a row in gpt_accounts.
type GPTAccount struct {
	ID                      int64      `gorm:"column:id;primaryKey;autoIncrement"`
	Name                    string     `gorm:"column:name"`
	AuthType                string     `gorm:"column:auth_type"`
	Email                   string     `gorm:"column:email"`
	ChatGPTAccountID        string     `gorm:"column:chatgpt_account_id"`
	PlanType                string     `gorm:"column:plan_type"`
	SubscriptionActiveUntil *time.Time `gorm:"column:subscription_active_until"`
	SubscriptionVerifiedAt  *time.Time `gorm:"column:subscription_verified_at"`
	InstallationID          string     `gorm:"column:installation_id"`
	Originator              string     `gorm:"column:originator"`
	UserAgent               string     `gorm:"column:user_agent"`
	PinUserAgentVersion     bool       `gorm:"column:pin_user_agent_version"`
	CredentialsEnc          []byte     `gorm:"column:credentials_enc"`
	ProxyEnc                []byte     `gorm:"column:proxy_enc"`
	ProxyDisplay            string     `gorm:"column:proxy_display"`
	TokenExpiresAt          *time.Time `gorm:"column:token_expires_at"`
	Status                  string     `gorm:"column:status"`
	StatusReason            string     `gorm:"column:status_reason"`
	AccountQuotaState       `gorm:"embedded"`
	AccountAutomationState  `gorm:"embedded"`
	TotalRequests           int64      `gorm:"column:total_requests"`
	LastUsedAt              *time.Time `gorm:"column:last_used_at"`
	LastError               string     `gorm:"column:last_error"`
	LastErrorAt             *time.Time `gorm:"column:last_error_at"`
	CreatedAt               time.Time  `gorm:"column:created_at"`
	UpdatedAt               time.Time  `gorm:"column:updated_at"`
}

func (GPTAccount) TableName() string { return "gpt_accounts" }

// AccountStatusRow carries minimal id, status, and token_expires_at columns for non-decrypting overview scans.
type AccountStatusRow struct {
	ID             int64      `gorm:"column:id"`
	Status         string     `gorm:"column:status"`
	TokenExpiresAt *time.Time `gorm:"column:token_expires_at"`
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

// TokenPayload holds encrypted OAuth tokens persisted inside gpt_accounts.credentials_enc.
type TokenPayload struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	IDToken      string `json:"id_token,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	IsFedRAMP    bool   `json:"is_fedramp,omitempty"`
}

// AccountView is the redacted representation of a GPT account safe for API responses.
// It never exposes OpenAI tokens or proxy passwords.
type AccountView struct {
	ID                      int64      `json:"id"`
	Name                    string     `json:"name"`
	AuthType                string     `json:"auth_type"`
	Email                   string     `json:"email"`
	ChatGPTAccountID        string     `json:"chatgpt_account_id"`
	PlanType                string     `json:"plan_type"`
	SubscriptionActiveUntil *time.Time `json:"subscription_active_until,omitempty"`
	SubscriptionVerifiedAt  *time.Time `json:"subscription_verified_at,omitempty"`
	InstallationID          string     `json:"installation_id"`
	Originator              string     `json:"originator"`
	UserAgent               string     `json:"user_agent"`
	PinUserAgentVersion     bool       `json:"pin_user_agent_version"`
	ProxyDisplay            string     `json:"proxy_display"`
	HasProxy                bool       `json:"has_proxy"`
	TokenExpiresAt          *time.Time `json:"token_expires_at,omitempty"`
	Status                  string     `json:"status"`
	StatusReason            string     `json:"status_reason"`
	AccountQuotaState
	AccountAutomationState
	TotalRequests       int64      `json:"total_requests"`
	LastUsedAt          *time.Time `json:"last_used_at,omitempty"`
	LastError           string     `json:"last_error"`
	LastErrorAt         *time.Time `json:"last_error_at,omitempty"`
	AccountAPIKey       string     `json:"account_api_key,omitempty"`
	AccountAPIKeyPrefix string     `json:"account_api_key_prefix,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

// WithoutAPIKey returns a copy of AccountView with the plaintext AccountAPIKey stripped.
func (v AccountView) WithoutAPIKey() AccountView {
	v.AccountAPIKey = ""
	return v
}

// AccountWithKey wraps an AccountView and its active bound cxh_ak_... key.
type AccountWithKey struct {
	Account       AccountView `json:"account"`
	AccountAPIKey string      `json:"account_api_key"`
	Created       bool        `json:"created"`
}

// AccountRuntime holds decrypted credentials and proxy details for upstream execution.
type AccountRuntime struct {
	Account        AccountView
	Tokens         TokenPayload
	ProxyURL       string
	AccountAPIKey  string
	ActiveAPIKeyID int64
}

// UpsertAccountInput carries parameters for CreateOrUpdateOAuthAccount.
type UpsertAccountInput struct {
	AccountID               int64
	AccountAPIKey           string
	Name                    string
	AuthType                string
	Email                   string
	ChatGPTAccountID        string
	PlanType                string
	SubscriptionActiveUntil *time.Time
	SubscriptionVerifiedAt  *time.Time
	InstallationID          string
	Originator              string
	UserAgent               string
	PinUserAgentVersion     bool
	HasPinUserAgentVersion  bool
	ClearClientIdentity     bool
	Tokens                  TokenPayload
	ProxyURL                string
	ClearProxy              bool
	AutoResetMode           string
	AutoResetThresholdDir   string
	AutoResetDays           *float64
	AutoCreditsMode         string
}

// ListAccountsFilter filters and paginates ListAccounts.
type ListAccountsFilter struct {
	Status   string
	PlanType string
	Search   string
	IDs      []int64
	Page     int
	PageSize int
	Offset   int
	Limit    int
	OrderBy  string // "id_desc" (default), "id_asc", "created_desc", "last_used_desc"
}

// AccountPatch carries optional field updates for UpdateAccountFields / PatchAccount.
type AccountPatch struct {
	Name                  *string
	ProxyURL              *string // nil = unchanged; "" = clear proxy; non-empty = validate & encrypt
	InstallationID        *string
	Originator            *string
	UserAgent             *string
	PinUserAgentVersion   *bool
	ClearClientIdentity   bool
	Status                *string
	StatusReason          *string
	AutoResetMode         *string
	AutoResetThresholdDir *string
	AutoResetDays         *float64
	ClearAutoResetDays    bool
	AutoCreditsMode       *string
}

// QuotaSnapshotUpdate carries partial quota, subscription, reset-credit, and Credits updates.
type QuotaSnapshotUpdate struct {
	PlanType              *string
	SubscriptionUntil     *time.Time
	SubscriptionVerified  *time.Time
	Quota5hPercent        *float64
	Quota5hResetAt        *time.Time
	ClearQuota5hResetAt   bool
	Quota7dPercent        *float64
	Quota7dResetAt        *time.Time
	ClearQuota7dResetAt   bool
	ResetCreditsAvailable *int
	ResetCreditsUpdatedAt *time.Time
	CreditsHasCredits     *bool
	CreditsUnlimited      *bool
	CreditsBalance        *string
}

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

// OverviewStats aggregates dashboard counters across accounts and API keys.
type OverviewStats struct {
	TotalAccounts       int64            `json:"total_accounts"`
	ActiveAccounts      int64            `json:"active_accounts"`
	RateLimitedAccounts int64            `json:"rate_limited_accounts"`
	AuthExpiredAccounts int64            `json:"auth_expired_accounts"`
	ErrorAccounts       int64            `json:"error_accounts"`
	DisabledAccounts    int64            `json:"disabled_accounts"`
	ByStatus            map[string]int64 `json:"by_status"`
	ByPlanType          map[string]int64 `json:"by_plan_type"`
	TotalRequests       int64            `json:"total_requests"`
	TotalResetCredits   int64            `json:"total_reset_credits"`
	AdminAPIKeys        int64            `json:"admin_api_keys"`
}
