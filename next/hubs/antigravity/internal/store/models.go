package store

import (
	"time"

	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// Shared status and role constants re-exported from subhub/store.
const (
	StatusActive      = subhubstore.StatusActive
	StatusError       = subhubstore.StatusError
	StatusAuthExpired = subhubstore.StatusAuthExpired
	StatusRateLimited = subhubstore.StatusRateLimited
	StatusRevoked     = subhubstore.StatusRevoked

	RoleAdmin  = subhubstore.RoleAdmin
	RoleViewer = subhubstore.RoleViewer

	// ResourceModels is the data-plane RBAC resource for Gemini model generation endpoints.
	ResourceModels = "models"
)

var (
	ErrNotFound           = subhubstore.ErrNotFound
	ErrInvalidCredentials = subhubstore.ErrInvalidCredentials
	ErrUserDisabled       = subhubstore.ErrUserDisabled
	ErrInvalidInput       = subhubstore.ErrInvalidInput
	ErrDuplicate          = subhubstore.ErrDuplicate

	// AllAccountStatuses lists every observation-only account status; none blocks upstream calls.
	AllAccountStatuses = subhubstore.AllAccountStatuses
)

type (
	User            = subhubstore.User
	APIKey          = subhubstore.APIKey
	APIKeyView      = subhubstore.APIKeyView
	SchemaMigration = subhubstore.SchemaMigration
)

// AccountProfile groups upstream Google identity and subscription tier columns.
type AccountProfile struct {
	SubjectID string `gorm:"column:subject_id" json:"subject_id"`
	PlanType  string `gorm:"column:plan_type" json:"plan_type"`
	PlanLabel string `gorm:"column:plan_label" json:"plan_label"`
	ProjectID string `gorm:"column:project_id" json:"project_id"`
}

// AccountHealthState groups ban/verification links, weekly reset second, and JSONB snapshots.
type AccountHealthState struct {
	BanCode         string `gorm:"column:ban_code" json:"ban_code"`
	VerifyURL       string `gorm:"column:verify_url" json:"verify_url"`
	AppealURL       string `gorm:"column:appeal_url" json:"appeal_url"`
	WeeklyResetUnix int64  `gorm:"column:weekly_reset_unix" json:"weekly_reset_unix"`
	QuotaJSON       string `gorm:"column:quota_json;type:jsonb" json:"-"`
	EgressJSON      string `gorm:"column:egress_json;type:jsonb" json:"-"`
}

// Account represents a row in antigravity_hub.accounts, grouping fields via embedded structs.
type Account struct {
	subhubstore.BaseAccount `gorm:"embedded"`
	AccountProfile          `gorm:"embedded"`
	AccountHealthState      `gorm:"embedded"`
}

func (Account) TableName() string { return "accounts" }

// TokenPayload holds encrypted Google OAuth credentials persisted in accounts.credentials_enc.
type TokenPayload struct {
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	Scope        string `json:"scope,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
}

// AccountView is the redacted store representation of an Account before live DTO enrichment.
type AccountView struct {
	ID             int64      `json:"id"`
	Name           string     `json:"name"`
	AuthType       string     `json:"auth_type"`
	Email          string     `json:"email"`
	KeyPrefix      string     `json:"key_prefix"`
	HasProxy       bool       `json:"has_proxy"`
	ProxyDisplay   string     `json:"proxy_display"`
	TokenExpiresAt *time.Time `json:"token_expires_at"`
	Status         string     `json:"status"`
	StatusReason   string     `json:"status_reason"`
	AccountProfile
	AccountHealthState
	TotalRequests int64      `json:"total_requests"`
	LastUsedAt    *time.Time `json:"last_used_at"`
	LastError     string     `json:"last_error"`
	LastErrorAt   *time.Time `json:"last_error_at"`
	AccountAPIKey string     `json:"account_api_key,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// WithoutAPIKey returns a copy of AccountView with the plaintext AccountAPIKey stripped.
func (v AccountView) WithoutAPIKey() AccountView {
	v.AccountAPIKey = ""
	return v
}

// AccountWithKey wraps an AccountView and its active bound agh_ak_... key.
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

// AccountPeerRow carries the columns behind the family-group and egress indexes.
type AccountPeerRow struct {
	ID              int64  `gorm:"column:id"`
	Email           string `gorm:"column:email"`
	PlanType        string `gorm:"column:plan_type"`
	Status          string `gorm:"column:status"`
	StatusReason    string `gorm:"column:status_reason"`
	BanCode         string `gorm:"column:ban_code"`
	VerifyURL       string `gorm:"column:verify_url"`
	WeeklyResetUnix int64  `gorm:"column:weekly_reset_unix"`
	QuotaJSON       string `gorm:"column:quota_json"`
	EgressJSON      string `gorm:"column:egress_json"`
	ProxyEnc        []byte `gorm:"column:proxy_enc"`
	ProxyURL        string `gorm:"-"`
}

// UpsertAccountInput carries parameters for CreateOrUpdateOAuthAccount.
type UpsertAccountInput struct {
	AccountID     int64
	AccountAPIKey string
	Name          string
	AuthType      string
	Email         string
	AccountProfile
	Tokens       TokenPayload
	ProxyURL     string
	ClearProxy   bool
	VerifyURL    string
	Status       string
	StatusReason string
	EgressJSON   string
}

// AccountProfilePatch updates optional discovered profile fields.
type AccountProfilePatch struct {
	Email     *string
	SubjectID *string
	PlanType  *string
	PlanLabel *string
	ProjectID *string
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
	OrderBy  string
}

// AccountPatch carries optional field updates for PatchAccount.
type AccountPatch struct {
	Name     *string
	ProxyURL *string // nil = unchanged; "" = clear proxy; non-empty = validate & encrypt
	// EgressJSON is the exit report of ProxyURL. It replaces the former proxy's; empty leaves the new exit unknown.
	EgressJSON string
}

// OverviewStats aggregates dashboard counters across accounts.
type OverviewStats struct {
	TotalAccounts        int64 `json:"total_accounts"`
	ActiveAccounts       int64 `json:"active"`
	RateLimitedAccounts  int64 `json:"rate_limited"`
	AuthExpiredAccounts  int64 `json:"auth_expired"`
	ErrorAccounts        int64 `json:"error"`
	VerificationRequired int64 `json:"verification_required"`
	BannedAccounts       int64 `json:"banned"`
}
