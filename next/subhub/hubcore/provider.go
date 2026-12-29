package hubcore

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"time"
)

// Provider names the platform-specific parts of a Hub. It is an optional domain contract, not a framework: nothing in
// this module takes a Provider and turns it into a running service, and implementing it is not required.
//
// A Hub is composed explicitly in its own module (see those in next/hubs): its main and routes put together the
// packages config, crypto, valkey, kvstore, store, authz, webui and httpapi. One that sends through a local CLI adds
// clibin and bridge; one that speaks to its upstream in Go leaves both out. Provider, Exchange, TokenRefresher and the
// capability interfaces (capabilities.go, found by type assertion) give the parts a common shape where that helps;
// whoever uses one also writes the code that calls it and keeps its promises.
type Provider interface {
	Identity() HubIdentity
	// Migrations holds the *.sql files of the Hub's schema, applied in filename order.
	Migrations() fs.FS

	// ValidateSettings checks and normalizes the global settings document before it is stored.
	ValidateSettings(raw []byte) (json.RawMessage, error)
	// FormatSettings returns the stored settings as the management API shows them.
	FormatSettings(stored []byte) any

	// InspectCredentials reads the identity, expiry and plan out of an account's credentials.
	InspectCredentials(raw []byte) (CredentialMeta, error)
	// RefreshToken exchanges a refresh token. TokenRefresher adds single-flight and early-rejection handling.
	// A permanent refusal is a *RefreshError of kind RefreshAuthRejected; anything else counts as transient.
	RefreshToken(ctx context.Context, in RefreshInput) (RefreshOutput, error)

	// PrepareExchange turns an authenticated data-plane request into one upstream exchange.
	PrepareExchange(ctx context.Context, in *InboundRequest) (*Exchange, error)
	// ClassifyFailure maps an upstream failure to the standard error contract, correcting misleading statuses
	// (a proxy's HTML 403 becomes 502 proxy_error, a content refusal becomes 400).
	ClassifyFailure(ctx context.Context, acc AccountView, failure UpstreamFailure) *HubError

	// ProbeAccount tests an account through the same path as real calls.
	ProbeAccount(ctx context.Context, acc AccountView, req ProbeRequest) (ProbeResult, error)
}

// AccountView is the runtime view of one account handed to a Provider. Secrets are never serialized.
type AccountView struct {
	ID             int64           `json:"id"`
	Name           string          `json:"name"`
	AuthType       string          `json:"auth_type"`
	Email          string          `json:"email"`
	SubjectID      string          `json:"subject_id"` // the upstream's unique account identity
	PlanType       string          `json:"plan_type"`
	Status         string          `json:"status"`
	TokenExpiresAt *time.Time      `json:"token_expires_at,omitempty"`
	Credentials    json.RawMessage `json:"-"`
	ProxyURL       string          `json:"-"`
}

// CredentialMeta is what a Provider reads out of credentials. A changed SubjectID means the account now belongs
// to somebody else, and all of its runtime state must be purged.
type CredentialMeta struct {
	Email          string     `json:"email,omitempty"`
	SubjectID      string     `json:"subject_id,omitempty"`
	PlanType       string     `json:"plan_type,omitempty"`
	TokenExpiresAt *time.Time `json:"token_expires_at,omitempty"`
	PlanExpiresAt  *time.Time `json:"plan_expires_at,omitempty"`
}

// HeaderPair is one request header. Requests carry a slice of pairs, not a map, because their order is part of
// the client fingerprint.
type HeaderPair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// QuotaWindow is one rate-limit window of an account, or of a single model when Model is set.
type QuotaWindow struct {
	Key         string     `json:"key"`             // e.g. "5h", "7d", "weekly"
	Model       string     `json:"model,omitempty"` // empty covers the whole account
	UsedPercent *float64   `json:"used_percent,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
}

// Balance is one prepaid balance of an account.
type Balance struct {
	Kind   string `json:"kind"` // e.g. "credits"
	Amount string `json:"amount"`
	Unit   string `json:"unit,omitempty"`
}

// CallerScope identifies the downstream caller. Session state of one account must never be shared across scopes.
type CallerScope struct {
	UserID   int64
	APIKeyID int64
}

// InboundRequest is an authenticated data-plane request.
type InboundRequest struct {
	Account            AccountView
	Caller             CallerScope
	Method             string
	Path               string
	RawQuery           string
	Header             http.Header // without hop-by-hop and Hub protocol headers
	Body               []byte
	RequestID          string
	SessionFingerprint string
	ClientProtocol     string
	Endpoint           string
	UpstreamModel      string
	IsProbe            bool
}

// UpstreamFailure describes a failed exchange: an upstream answer, or a transport error when Status is zero.
type UpstreamFailure struct {
	Status       int
	Header       http.Header
	Body         []byte // possibly truncated
	Model        string
	TransportErr error
}

// ProbeRequest selects what ProbeAccount sends. Empty fields use the platform's defaults.
type ProbeRequest struct {
	Model     string `json:"model,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
	Transport string `json:"transport,omitempty"`
}

// ProbeResult is the outcome of ProbeAccount.
type ProbeResult struct {
	OK            bool      `json:"ok"`
	StatusCode    int       `json:"status_code,omitempty"`
	Transport     string    `json:"transport,omitempty"`
	Model         string    `json:"model,omitempty"`
	ResponseModel string    `json:"response_model,omitempty"`
	OutputText    string    `json:"output_text,omitempty"`
	LatencyMS     int64     `json:"latency_ms,omitempty"`
	Error         *HubError `json:"error,omitempty"`
}
