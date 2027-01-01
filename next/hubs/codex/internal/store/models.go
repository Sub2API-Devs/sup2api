package store

import (
	"time"

	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// The shared part of the schema, under the names this module uses.
const (
	StatusActive      = subhubstore.StatusActive
	StatusError       = subhubstore.StatusError
	StatusAuthExpired = subhubstore.StatusAuthExpired
	StatusRateLimited = subhubstore.StatusRateLimited
	StatusRevoked     = subhubstore.StatusRevoked

	RoleAdmin  = subhubstore.RoleAdmin
	RoleViewer = subhubstore.RoleViewer

	AutoModeInherit = "inherit"
	AutoModeOn      = "on"
	AutoModeOff     = "off"

	// TimezoneProxy is the timezone of a new account: that of its proxy.
	TimezoneProxy = "proxy"

	// ResourceResponses and ResourceImages are the data-plane RBAC resources of codex-hub.
	ResourceResponses = "responses"
	ResourceImages    = "images"
)

var (
	ErrNotFound           = subhubstore.ErrNotFound
	ErrInvalidCredentials = subhubstore.ErrInvalidCredentials
	ErrUserDisabled       = subhubstore.ErrUserDisabled
	ErrInvalidInput       = subhubstore.ErrInvalidInput
	ErrDuplicate          = subhubstore.ErrDuplicate

	// AllAccountStatuses lists every observed upstream account status. None of them blocks calls.
	AllAccountStatuses = subhubstore.AllAccountStatuses
)

type (
	User            = subhubstore.User
	APIKey          = subhubstore.APIKey
	APIKeyView      = subhubstore.APIKeyView
	SchemaMigration = subhubstore.SchemaMigration
)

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

// AccountAutomationState groups per-account automatic reset, Credits fallback, and telemetry override settings.
type AccountAutomationState struct {
	AutoResetMode         string   `gorm:"column:auto_reset_mode" json:"auto_reset_mode"`
	AutoResetThresholdDir string   `gorm:"column:auto_reset_threshold_dir" json:"auto_reset_threshold_dir"`
	AutoResetDays         *float64 `gorm:"column:auto_reset_days" json:"auto_reset_days,omitempty"`
	AutoCreditsMode       string   `gorm:"column:auto_credits_mode" json:"auto_credits_mode"`
	TelemetryMode         string   `gorm:"column:telemetry_mode" json:"telemetry_mode"`
}

// AccountTimezoneState is the chosen time zone ("proxy", "global" or an IANA name) and the one found for the proxy with
// the fingerprint ProxyTimezoneFP, "" when unknown.
type AccountTimezoneState struct {
	Timezone        string `gorm:"column:timezone" json:"timezone"`
	ProxyTimezone   string `gorm:"column:proxy_timezone" json:"proxy_timezone"`
	ProxyTimezoneFP string `gorm:"column:proxy_timezone_fp" json:"-"`
}

// GPTAccount represents a row in gpt_accounts: the columns every Hub has and the Codex ones.
type GPTAccount struct {
	subhubstore.BaseAccount `gorm:"embedded"`
	ChatGPTAccountID        string     `gorm:"column:chatgpt_account_id"`
	PlanType                string     `gorm:"column:plan_type"`
	SubscriptionActiveUntil *time.Time `gorm:"column:subscription_active_until"`
	SubscriptionVerifiedAt  *time.Time `gorm:"column:subscription_verified_at"`
	InstallationID          string     `gorm:"column:installation_id"`
	Originator              string     `gorm:"column:originator"`
	UserAgent               string     `gorm:"column:user_agent"`
	PinUserAgentVersion     bool       `gorm:"column:pin_user_agent_version"`
	AccountQuotaState       `gorm:"embedded"`
	AccountAutomationState  `gorm:"embedded"`
	AccountTimezoneState    `gorm:"embedded"`
}

func (GPTAccount) TableName() string { return "gpt_accounts" }

// AccountStatusRow carries minimal id, status, and token_expires_at columns for non-decrypting overview scans.
type AccountStatusRow struct {
	ID             int64      `gorm:"column:id"`
	Status         string     `gorm:"column:status"`
	TokenExpiresAt *time.Time `gorm:"column:token_expires_at"`
}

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
	AccountTimezoneState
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
	TelemetryMode           string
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
	AutoResetMode         *string
	AutoResetThresholdDir *string
	AutoResetDays         *float64
	ClearAutoResetDays    bool
	AutoCreditsMode       *string
	TelemetryMode         *string
	Timezone              *string // the caller checks it
}

// TouchesTransportOrIdentity reports whether p submits any proxy or client identity field.
func (p AccountPatch) TouchesTransportOrIdentity() bool {
	return p.ProxyURL != nil ||
		p.InstallationID != nil ||
		p.Originator != nil ||
		p.UserAgent != nil ||
		p.PinUserAgentVersion != nil ||
		p.ClearClientIdentity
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

// OverviewStats aggregates dashboard counters across accounts and API keys.
type OverviewStats struct {
	TotalAccounts       int64            `json:"total_accounts"`
	ActiveAccounts      int64            `json:"active_accounts"`
	RateLimitedAccounts int64            `json:"rate_limited_accounts"`
	AuthExpiredAccounts int64            `json:"auth_expired_accounts"`
	ErrorAccounts       int64            `json:"error_accounts"`
	ByStatus            map[string]int64 `json:"by_status"`
	ByPlanType          map[string]int64 `json:"by_plan_type"`
	TotalRequests       int64            `json:"total_requests"`
	TotalResetCredits   int64            `json:"total_reset_credits"`
	AdminAPIKeys        int64            `json:"admin_api_keys"`
}
