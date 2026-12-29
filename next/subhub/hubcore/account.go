package hubcore

import (
	"encoding/json"
	"time"
)

// AccountView is the runtime view of one account handed to a platform backend. Secrets are never serialized.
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

// CredentialMeta is what a platform reads out of credentials. A changed SubjectID means the account now belongs
// to somebody else, and all of its runtime state must be purged.
type CredentialMeta struct {
	Email          string     `json:"email,omitempty"`
	SubjectID      string     `json:"subject_id,omitempty"`
	PlanType       string     `json:"plan_type,omitempty"`
	TokenExpiresAt *time.Time `json:"token_expires_at,omitempty"`
	PlanExpiresAt  *time.Time `json:"plan_expires_at,omitempty"`
}

// CallerScope identifies the downstream caller. Session state of one account must never be shared across scopes.
type CallerScope struct {
	UserID   int64
	APIKeyID int64
}
