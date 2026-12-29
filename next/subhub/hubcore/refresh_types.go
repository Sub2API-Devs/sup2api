package hubcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// RefreshReason says why a token is refreshed.
type RefreshReason string

const (
	// RefreshProactive refreshes a token that is missing or about to expire.
	RefreshProactive RefreshReason = "proactive"
	// RefreshUnauthorized recovers from an upstream 401.
	RefreshUnauthorized RefreshReason = "unauthorized_recovery"
	// RefreshForced is requested by an operator.
	RefreshForced RefreshReason = "forced"
)

// TokenState is the part of an account's credentials the refresh coordinator works with.
type TokenState struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time // zero when unknown
}

// usableAt reports whether the access token is known to be still valid at now.
func (t TokenState) usableAt(now time.Time) bool {
	return t.AccessToken != "" && t.ExpiresAt.After(now)
}

// RefreshInput is one refresh request to a Provider.
type RefreshInput struct {
	Account      AccountView
	RefreshToken string
	Reason       RefreshReason
}

// RefreshOutput is a successful refresh. An empty NewRefreshToken keeps the old one: some platforms do not
// rotate it.
type RefreshOutput struct {
	AccessToken     string
	NewRefreshToken string
	ExpiresAt       time.Time
	// CredentialsPatch holds further platform fields to merge into the stored credentials.
	CredentialsPatch json.RawMessage
	Meta             CredentialMeta
}

// RefreshErrorKind separates a permanent refusal from a failure worth retrying.
type RefreshErrorKind string

const (
	RefreshAuthRejected RefreshErrorKind = "auth_rejected"
	RefreshTransient    RefreshErrorKind = "transient"
)

// RefreshError is a failed refresh. Message must already be free of secrets.
type RefreshError struct {
	Kind       RefreshErrorKind
	AccountID  int64
	StatusCode int
	OAuthCode  string
	Message    string
	Err        error
}

// Error implements error.
func (e *RefreshError) Error() string {
	return fmt.Sprintf("token refresh (%s): %s", e.Kind, e.Message)
}

// Unwrap returns the underlying error, if any.
func (e *RefreshError) Unwrap() error { return e.Err }

// HubError returns e in the standard contract.
func (e *RefreshError) HubError() *HubError {
	if e.Kind == RefreshAuthRejected {
		return &HubError{HTTPStatus: http.StatusUnauthorized, Type: TypeInvalidRequest, Code: CodeUpstreamAuthRejected, Message: e.Message}
	}
	return &HubError{
		HTTPStatus: http.StatusServiceUnavailable, Type: TypeUpstream, Code: CodeUpstreamRefreshTransient,
		Message: "Upstream token refresh is temporarily unavailable / 上游令牌刷新暂时失败，请稍后重试",
	}
}

// IsAuthRejected reports whether err is a permanent refresh refusal.
func IsAuthRejected(err error) bool {
	var re *RefreshError
	return errors.As(err, &re) && re.Kind == RefreshAuthRejected
}

// TokenBackend loads and stores account tokens for a TokenRefresher.
type TokenBackend interface {
	LoadTokens(ctx context.Context, accountID int64) (AccountView, TokenState, error)
	// SaveTokens persists a refresh. next already carries the refresh token to keep.
	SaveTokens(ctx context.Context, accountID int64, next TokenState, out RefreshOutput) error
	// MarkRefreshRejected records a permanent refusal for operators to see.
	MarkRefreshRejected(ctx context.Context, accountID int64, reason string) error
}
