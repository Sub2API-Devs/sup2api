package store

import (
	"errors"
	"time"

	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// The shared part of the schema, under the names this module uses.
const (
	StatusActive      = subhubstore.StatusActive
	StatusError       = subhubstore.StatusError
	StatusAuthExpired = subhubstore.StatusAuthExpired
	StatusRateLimited = subhubstore.StatusRateLimited

	RoleViewer = subhubstore.RoleViewer

	// The data-plane RBAC resources of grok-hub.
	ResourceResponses = "responses"
	ResourceChat      = "chat"
	ResourceImages    = "images"
	ResourceMedia     = "media"
	ResourceModels    = "models"
)

var (
	ErrNotFound           = subhubstore.ErrNotFound
	ErrInvalidCredentials = subhubstore.ErrInvalidCredentials
	ErrUserDisabled       = subhubstore.ErrUserDisabled
	ErrInvalidInput       = subhubstore.ErrInvalidInput
	ErrDuplicate          = subhubstore.ErrDuplicate
	ErrProxyRequired      = errors.New("the account would have no proxy")
)

type (
	APIKey      = subhubstore.APIKey
	BaseAccount = subhubstore.BaseAccount
)

// Profile is who an access token belongs to.
type Profile struct {
	UserID        string `gorm:"column:user_id" json:"user_id"`
	PrincipalType string `gorm:"column:principal_type" json:"principal_type"`
	PrincipalID   string `gorm:"column:principal_id" json:"principal_id"`
	TeamID        string `gorm:"column:team_id" json:"team_id"`
}

// ClientOverrides are the per-account client settings; an empty one follows the Hub's settings. AgentID is always set.
type ClientOverrides struct {
	AgentID          string `gorm:"column:agent_id" json:"agent_id"`
	BaseURL          string `gorm:"column:base_url" json:"base_url"`
	ClientVersion    string `gorm:"column:client_version" json:"client_version"`
	ClientIdentifier string `gorm:"column:client_identifier" json:"client_identifier"`
	UserAgent        string `gorm:"column:user_agent" json:"user_agent"`
}

// Billing is the last known usage. A nil field was never reported.
type Billing struct {
	QuotaWindowKey      string     `gorm:"column:quota_window_key" json:"quota_window_key"`
	QuotaUsedPercent    *float64   `gorm:"column:quota_used_percent" json:"quota_used_percent"`
	QuotaResetAt        *time.Time `gorm:"column:quota_reset_at" json:"quota_reset_at"`
	MonthlyLimitCents   *int64     `gorm:"column:monthly_limit_cents" json:"monthly_limit_cents"`
	MonthlyUsedCents    *int64     `gorm:"column:monthly_used_cents" json:"monthly_used_cents"`
	PrepaidBalanceCents *int64     `gorm:"column:prepaid_balance_cents" json:"prepaid_balance_cents"`
	PeriodStart         *time.Time `gorm:"column:period_start" json:"period_start"`
	PeriodEnd           *time.Time `gorm:"column:period_end" json:"period_end"`
	BillingUpdatedAt    *time.Time `gorm:"column:billing_updated_at" json:"billing_updated_at"`
}

// BillingUpdate is the result of a usage query.
type BillingUpdate struct {
	Billing
	Plan string // empty keeps the old one
	// CreditsReadable says that the quota window and its period are known. Otherwise the account keeps those it has.
	CreditsReadable bool
	// MonthlyReadable says the same of the monthly amounts, which most queries do not ask for.
	MonthlyReadable bool
}

// Account is a row of accounts. Its JSON form carries no secrets.
type Account struct {
	BaseAccount     `gorm:"embedded"`
	Profile         `gorm:"embedded"`
	PlanType        string `gorm:"column:plan_type" json:"plan_type"`
	ClientOverrides `gorm:"embedded"`
	Billing         `gorm:"embedded"`
}

// TableName implements gorm's Tabler.
func (Account) TableName() string { return "accounts" }

// AccountView is an account as the API shows it. AccountAPIKey is only for callers that may manage the account.
type AccountView struct {
	Account
	HasProxy            bool   `json:"has_proxy"`
	AccountAPIKey       string `json:"account_api_key,omitempty"`
	AccountAPIKeyPrefix string `json:"account_api_key_prefix,omitempty"`
}

// WithoutAPIKey returns a copy of v with the plaintext key stripped.
func (v AccountView) WithoutAPIKey() AccountView {
	v.AccountAPIKey = ""
	return v
}

// Tokens is the content of accounts.credentials_enc.
type Tokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	IDToken      string `json:"id_token,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"` // Unix seconds, 0 when unknown
	// The SHA-256 of the tokens the account was last imported with. They outlive refreshes, so that importing the same
	// tokens again is recognized after xAI rotated them.
	ImportedRefreshHash string `json:"imported_refresh_hash,omitempty"`
	ImportedAccessHash  string `json:"imported_access_hash,omitempty"`
}

// AccountRuntime is an account with everything an upstream call needs.
type AccountRuntime struct {
	Account
	Tokens         Tokens
	ProxyURL       string
	ActiveAPIKeyID int64
	// Generation is set by the engine. What a call leaves behind is dropped once the account is in a later one.
	Generation uint64
}

// UpsertInput creates an account, or authorizes an existing one again.
type UpsertInput struct {
	AccountID int64 // zero creates an account
	// UpsertByIdentity updates the account of the same agent or login instead of creating a second one.
	UpsertByIdentity bool
	// IsImport marks tokens that were in use elsewhere before. Unlike those of a new login they may be older than what
	// the account has.
	IsImport bool
	Name     string
	AuthType string
	Email    string
	Profile  Profile
	Tokens   Tokens
	// Client fields that are empty keep what an existing account has, unless ClearClientIdentity resets them.
	Client              ClientOverrides
	ClearClientIdentity bool
	ProxyURL            string // empty keeps the proxy of an existing account
	ClearProxy          bool
	RequireProxy        bool // refuses, with ErrProxyRequired, to leave the account without a proxy
}

// UpsertResult is the saved account with its key.
type UpsertResult struct {
	Account       AccountView
	AccountAPIKey string
	Created       bool
	// SessionReset is set when the account now looks like another client: the conversations of the previous one must
	// not be used again.
	SessionReset bool
	// KeptExistingTokens is set when an import repeated an earlier one: the account keeps its own, newer tokens.
	KeptExistingTokens bool
}

// ListFilter filters and paginates ListAccounts.
type ListFilter struct {
	Status   string
	PlanType string
	Search   string
	Page     int
	PageSize int
}

// AccountPatch carries optional field updates; nil leaves a field alone.
type AccountPatch struct {
	Name             *string
	ProxyURL         *string // empty removes the proxy
	AgentID          *string
	BaseURL          *string
	ClientVersion    *string
	ClientIdentifier *string
	UserAgent        *string
}
