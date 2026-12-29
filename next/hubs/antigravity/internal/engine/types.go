package engine

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

var (
	googleRefreshTokenRE = regexp.MustCompile(`1//[0-9A-Za-z._/-]{16,}`)
	googleAccessTokenRE  = regexp.MustCompile(`\bya29\.[0-9A-Za-z._/-]{16,}`)
)

// TierLabels maps official Google Cloud Code / Antigravity tier IDs to display labels.
var TierLabels = map[string]string{
	"free-tier":          "Free",
	"standard-tier":      "Free",
	"g1-pro-tier":        "Google AI Pro",
	"g1-pro-plus-tier":   "Google AI Pro+",
	"g1-ultra-lite-tier": "Google AI Ultra Lite",
	"g1-ultra-tier":      "Google AI Ultra",
	"acp-paid-tier":      "Antigravity Paid (ACP)",
	"acp-tier":           "Antigravity ACP",
}

// TierLabelFor returns the human-readable subscription tier label for planType.
func TierLabelFor(planType string) string {
	if lbl, ok := TierLabels[planType]; ok {
		return lbl
	}
	return planType
}

// AccountTokens holds decrypted Google OAuth credentials for runtime execution.
type AccountTokens struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	Scope        string
	ExpiresAt    time.Time
}

// AccountRecord represents one loaded account with decrypted credentials and proxy URL.
type AccountRecord struct {
	ID              int64
	Name            string
	AuthType        string
	Email           string
	SubjectID       string
	PlanType        string
	PlanLabel       string
	ProjectID       string
	ProxyURL        string
	ProxyDisplay    string
	Status          string
	StatusReason    string
	BanCode         string
	VerifyURL       string
	AppealURL       string
	WeeklyResetUnix int64
	QuotaJSON       string
	EgressJSON      string
	Tokens          AccountTokens
	Generation      uint64 // see generations
}

// AccountPeer holds non-sensitive peer metadata for O(1) family-group and egress indexing.
type AccountPeer struct {
	ID              int64
	Email           string
	PlanType        string
	Status          string
	StatusReason    string
	BanCode         string
	VerifyURL       string
	WeeklyResetUnix int64
	QuotaJSON       string
	EgressJSON      string
	ProxyFP         string // StaticProxyFingerprint of the account's proxy
}

// TaintedEgress is an exit IP or static proxy once used by a banned account, which may be deleted by now.
type TaintedEgress struct {
	IP              string
	ProxyFP         string
	SourceAccountID int64
	BanCode         string
}

// DiscoveredProfile carries optional Google account profile updates.
type DiscoveredProfile struct {
	Email     string
	SubjectID string
	PlanType  string
	PlanLabel string
	ProjectID string
}

// ErrCredentialsChanged is what the conditional token writes of AccountBackend return when the account no longer
// holds the refresh token the write is based on.
var ErrCredentialsChanged = errors.New("account credentials changed meanwhile")

// AccountBackend abstracts store persistence for Engine without importing internal/store.
type AccountBackend interface {
	LoadTokens(ctx context.Context, accountID int64) (hubcore.AccountView, hubcore.TokenState, error)
	SaveRefreshedTokens(ctx context.Context, accountID int64, usedRefreshToken string, next hubcore.TokenState) error
	MarkRefreshRejected(ctx context.Context, accountID int64, usedRefreshToken, reason string) error
	SaveRotatedRefreshToken(ctx context.Context, accountID int64, baselineRefreshToken, newRefreshToken, discoveredEmail string) error

	GetAccountRecord(ctx context.Context, accountID int64) (*AccountRecord, error)
	// FindAccountBySubject returns the account of a Google subject_id, or 0 when the Hub has none.
	FindAccountBySubject(ctx context.Context, subjectID string) (int64, error)
	ListAccountPeers(ctx context.Context) ([]AccountPeer, error)
	ListTaintedEgress(ctx context.Context) ([]TaintedEgress, error)
	SaveAccountQuota(ctx context.Context, accountID int64, quotaJSON string, weeklyResetUnix int64, prof *DiscoveredProfile) error
	SaveAccountEgress(ctx context.Context, accountID int64, egressJSON string) error
	RecordVerificationRequired(ctx context.Context, accountID int64, verifyURL, reason, callErr string, recordCall bool) error
	// RecordAccountBanned also remembers the account's exit IP and static proxy as tainted.
	RecordAccountBanned(ctx context.Context, accountID int64, banCode, appealURL, reason, callErr string, recordCall bool) error
	// ClearIssuesAndActivate is for a passed probe; RecordDataPlaneSuccess keeps a ban or a pending verification.
	ClearIssuesAndActivate(ctx context.Context, accountID int64, prof *DiscoveredProfile, recordCall bool) error
	RecordDataPlaneSuccess(ctx context.Context, accountID int64) error
	TransitionStatus(ctx context.Context, accountID int64, nextStatus, reason string) error
	RecordCallOutcome(ctx context.Context, accountID int64, httpStatus int, callErr string, completed bool) error
}

// OAuthSessionStore persists encrypted PKCE session blobs in Valkey.
type OAuthSessionStore interface {
	SaveOAuthSession(ctx context.Context, flow, sessionID string, sealed []byte, ttl time.Duration) error
	GetOAuthSession(ctx context.Context, flow, sessionID string) ([]byte, error)
	DeleteOAuthSession(ctx context.Context, flow, sessionID string) error
}

// OAuthSessionSealer encrypts and authenticates PKCE session payloads with AAD binding.
type OAuthSessionSealer interface {
	Seal(flow, sessionID string, plaintext []byte) ([]byte, error)
	Unseal(flow, sessionID string, ciphertext []byte) ([]byte, error)
}

// QuotaWindowDTO represents the 5h or 7d rate-limit window in AccountDTO.quota and /account/usage.
type QuotaWindowDTO struct {
	Key         string  `json:"key"`
	UsedPercent float64 `json:"used_percent"`
	ResetsAt    string  `json:"resets_at"`
}

// ModelQuotaDTO represents one per-model quota bucket in AccountDTO.quota and /account/usage.
type ModelQuotaDTO struct {
	Model       string  `json:"model"`
	UsedPercent float64 `json:"used_percent"`
	ResetsAt    string  `json:"resets_at"`
}

// QuotaDTO holds the structured quota snapshot of an account.
type QuotaDTO struct {
	Windows   []QuotaWindowDTO `json:"windows"`
	Models    []ModelQuotaDTO  `json:"models"`
	FetchedAt string           `json:"fetched_at"`
}

// UsageResponse is the top-level payload returned by GET /api/v1/account/usage (no data envelope)
// and nested under data.usage in POST /api/v1/accounts/:id/refresh-usage.
type UsageResponse struct {
	Windows   []QuotaWindowDTO `json:"windows"`
	Models    []ModelQuotaDTO  `json:"models"`
	PlanType  string           `json:"plan_type"`
	PlanLabel string           `json:"plan_label"`
	ProjectID string           `json:"project_id"`
	FetchedAt string           `json:"fetched_at"`
	// PreflightBlocked says that generation calls are still refused before they leave the Hub (family group or
	// egress policy), whatever the windows show; PreflightReason says why.
	PreflightBlocked bool   `json:"preflight_blocked,omitempty"`
	PreflightReason  string `json:"preflight_reason,omitempty"`
}

// EgressReport is the contract §2.1 & §2.4 egress inspection snapshot.
type EgressReport struct {
	IP                string   `json:"ip"`
	Country           string   `json:"country"`
	Region            string   `json:"region"`
	City              string   `json:"city"`
	Timezone          string   `json:"timezone"`
	Org               string   `json:"org"`
	ASNKind           string   `json:"asn_kind"`
	ASNRisk           string   `json:"asn_risk"`
	ASNLabel          string   `json:"asn_label"`
	Subnet24          string   `json:"subnet24"`
	SubnetPeers       []int64  `json:"subnet_peers"`
	TaintedBy         string   `json:"tainted_by"`
	Verdict           string   `json:"verdict"`
	Warnings          []string `json:"warnings"`
	CheckedAt         string   `json:"checked_at"`
	ProxyHost         string   `json:"proxy_host,omitempty"`
	ProxyRotating     bool     `json:"proxy_rotating,omitempty"`
	ProxyHostWarnings []string `json:"proxy_host_warnings,omitempty"`
}

// FamilyGroupInfo describes shared Google One family-group peers detected via exact weekly reset second.
type FamilyGroupInfo struct {
	ResetAt       string   `json:"reset_at"`
	ResetUnix     int64    `json:"reset_unix"`
	PeerIDs       []int64  `json:"peer_ids"`
	PeerEmails    []string `json:"peer_emails"`
	BannedPeerIDs []int64  `json:"banned_peer_ids"`
	HasBannedPeer bool     `json:"has_banned_peer"`
	Severity      string   `json:"severity"`
	Message       string   `json:"message"`
}

// ProbeResult is the response payload of POST /api/v1/accounts/:id/test and POST /api/v1/account/test.
type ProbeResult struct {
	OK            bool   `json:"ok"`
	Status        string `json:"status"`
	StatusCode    int    `json:"status_code"`
	Transport     string `json:"transport"`
	Model         string `json:"model"`
	ResponseModel string `json:"response_model,omitempty"`
	LatencyMs     int64  `json:"latency_ms"`
	OutputText    string `json:"output_text,omitempty"`
	InputTokens   int    `json:"input_tokens,omitempty"`
	OutputTokens  int    `json:"output_tokens,omitempty"`
	PlanType      string `json:"plan_type,omitempty"`
	PlanLabel     string `json:"plan_label,omitempty"`
	ProjectID     string `json:"project_id,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	Message       string `json:"message,omitempty"`
	VerifyURL     string `json:"verify_url,omitempty"`
	AppealURL     string `json:"appeal_url,omitempty"`
}

// RedactSecrets scrubs proxy credentials, explicit OAuth secrets, Google 1//... & ya29.... tokens, and Hub keys.
func RedactSecrets(redactor *hubcore.Redactor, msg, proxyURL string, secrets ...string) string {
	if msg == "" {
		return ""
	}
	s := hubcore.ScrubURLCredentials(msg, proxyURL)
	s = hubcore.RedactSecrets(s, secrets...)
	s = googleRefreshTokenRE.ReplaceAllString(s, "[redacted-google-rt]")
	s = googleAccessTokenRE.ReplaceAllString(s, "[redacted-google-at]")
	return redactor.Redact(s)
}
