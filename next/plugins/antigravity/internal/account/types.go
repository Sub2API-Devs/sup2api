// Package account implements Antigravity Hub account credentials, OAuth /
// refresh-token / direct-key authorization routes, lifecycle synchronization,
// quota parsing, subscription/egress summaries, and verification recovery probes.
package account

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// TypeOAuth is the Antigravity plugin's account type ID.
	TypeOAuth = "antigravity_oauth"

	// MaskedSecret is the placeholder core sends for unchanged stored secrets.
	MaskedSecret = subhubclient.MaskedSecret
)

// KnownAccountType reports whether typ is an account type of this plugin.
func KnownAccountType(typ string) bool {
	return typ == TypeOAuth
}

// Credentials holds the bound Antigravity Hub account credentials. Only
// account_api_key and remote_account_id are persisted in Sup2API; optional
// metadata fields are populated transiently in auth route responses.
type Credentials struct {
	AccountAPIKey   string `json:"account_api_key"`
	RemoteAccountID int64  `json:"remote_account_id,omitempty"`
	Email           string `json:"email,omitempty"`
	PlanType        string `json:"plan_type,omitempty"`
	PlanLabel       string `json:"plan_label,omitempty"`
	ProjectID       string `json:"project_id,omitempty"`
	AuthType        string `json:"auth_type,omitempty"`
	SubjectID       string `json:"subject_id,omitempty"`
	TokenExpiresAt  string `json:"token_expires_at,omitempty"`
}

// EgressReport summarizes an account's outbound IP / ASN / /24 health check.
type EgressReport struct {
	IP          string   `json:"ip,omitempty"`
	Country     string   `json:"country,omitempty"`
	Region      string   `json:"region,omitempty"`
	City        string   `json:"city,omitempty"`
	Timezone    string   `json:"timezone,omitempty"`
	Org         string   `json:"org,omitempty"`
	ASNKind     string   `json:"asn_kind,omitempty"`
	ASNRisk     string   `json:"asn_risk,omitempty"`
	ASNLabel    string   `json:"asn_label,omitempty"`
	Subnet24    string   `json:"subnet24,omitempty"`
	SubnetPeers []int64  `json:"subnet_peers,omitempty"`
	TaintedBy   string   `json:"tainted_by,omitempty"`
	Verdict     string   `json:"verdict,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
	CheckedAt   string   `json:"checked_at,omitempty"`
}

// FamilyGroupReport summarizes shared weekly quota reset correlation.
type FamilyGroupReport struct {
	ResetAt       string   `json:"reset_at,omitempty"`
	ResetUnix     int64    `json:"reset_unix,omitempty"`
	PeerIDs       []int64  `json:"peer_ids,omitempty"`
	PeerEmails    []string `json:"peer_emails,omitempty"`
	BannedPeerIDs []int64  `json:"banned_peer_ids,omitempty"`
	HasBannedPeer bool     `json:"has_banned_peer"`
	Severity      string   `json:"severity,omitempty"`
	Message       string   `json:"message,omitempty"`
}

// QuotaWindowDTO represents a 5h or 7d usage window in AccountDTO.
type QuotaWindowDTO struct {
	Key         string  `json:"key"`
	UsedPercent float64 `json:"used_percent"`
	ResetsAt    string  `json:"resets_at,omitempty"`
}

// ModelQuotaDTO represents a per-model usage entry in AccountDTO.
type ModelQuotaDTO struct {
	Model       string  `json:"model"`
	UsedPercent float64 `json:"used_percent"`
	ResetsAt    string  `json:"resets_at,omitempty"`
}

// QuotaDTO represents the quota object inside AccountDTO.
type QuotaDTO struct {
	Windows   []QuotaWindowDTO `json:"windows,omitempty"`
	Models    []ModelQuotaDTO  `json:"models,omitempty"`
	FetchedAt string           `json:"fetched_at,omitempty"`
}

// RemoteAccountView mirrors antigravity-hub's AccountDTO for detail views and
// auth route responses.
type RemoteAccountView struct {
	ID              int64              `json:"id,omitempty"`
	RemoteAccountID int64              `json:"remote_account_id,omitempty"`
	Name            string             `json:"name,omitempty"`
	AuthType        string             `json:"auth_type,omitempty"`
	Email           string             `json:"email,omitempty"`
	SubjectID       string             `json:"subject_id,omitempty"`
	PlanType        string             `json:"plan_type,omitempty"`
	PlanLabel       string             `json:"plan_label,omitempty"`
	ProjectID       string             `json:"project_id,omitempty"`
	KeyPrefix       string             `json:"key_prefix,omitempty"`
	HasProxy        bool               `json:"has_proxy"`
	ProxyDisplay    string             `json:"proxy_display,omitempty"`
	TokenExpiresAt  string             `json:"token_expires_at,omitempty"`
	Status          string             `json:"status,omitempty"`
	StatusReason    string             `json:"status_reason,omitempty"`
	BanCode         string             `json:"ban_code,omitempty"`
	VerifyURL       string             `json:"verify_url,omitempty"`
	AppealURL       string             `json:"appeal_url,omitempty"`
	WeeklyResetUnix int64              `json:"weekly_reset_unix,omitempty"`
	Quota           *QuotaDTO          `json:"quota,omitempty"`
	Egress          *EgressReport      `json:"egress,omitempty"`
	FamilyGroup     *FamilyGroupReport `json:"family_group,omitempty"`
	SessionActive   bool               `json:"session_active"`
	TotalRequests   int64              `json:"total_requests"`
	LastUsedAt      string             `json:"last_used_at,omitempty"`
	LastError       string             `json:"last_error,omitempty"`
	LastErrorAt     string             `json:"last_error_at,omitempty"`
	CreatedAt       string             `json:"created_at,omitempty"`
	UpdatedAt       string             `json:"updated_at,omitempty"`
}

// AccountSummary is the lightweight cached per-account snapshot served by
// POST /subscription/summary and used to supplement POST /issue/summary.
type AccountSummary struct {
	RemoteAccountID int64              `json:"remote_account_id,omitempty"`
	Email           string             `json:"email,omitempty"`
	PlanType        string             `json:"plan_type,omitempty"`
	PlanLabel       string             `json:"plan_label,omitempty"`
	ProjectID       string             `json:"project_id,omitempty"`
	RemoteStatus    string             `json:"remote_status,omitempty"`
	StatusReason    string             `json:"status_reason,omitempty"`
	BanCode         string             `json:"ban_code,omitempty"`
	VerifyURL       string             `json:"verify_url,omitempty"`
	AppealURL       string             `json:"appeal_url,omitempty"`
	Egress          *EgressReport      `json:"egress,omitempty"`
	FamilyGroup     *FamilyGroupReport `json:"family_group,omitempty"`
	SessionActive   bool               `json:"session_active,omitempty"`
	UpdatedAt       int64              `json:"updated_at,omitempty"`
}

func (s AccountSummary) known() bool {
	return s.PlanType != "" || s.PlanLabel != "" || s.ProjectID != "" || s.Email != "" ||
		s.Egress != nil || s.FamilyGroup != nil || s.VerifyURL != "" || s.AppealURL != "" ||
		s.StatusReason != "" || s.BanCode != ""
}

// Summary converts Credentials into an initial AccountSummary fallback.
func (c Credentials) Summary() AccountSummary {
	return AccountSummary{
		RemoteAccountID: c.RemoteAccountID,
		Email:           c.Email,
		PlanType:        c.PlanType,
		PlanLabel:       c.PlanLabel,
		ProjectID:       c.ProjectID,
	}
}

// ParseCredentials parses stored account credentials JSON.
func ParseCredentials(raw string) (Credentials, error) {
	if strings.TrimSpace(raw) == "" {
		return Credentials{}, nil
	}
	var wire struct {
		AccountAPIKey   string          `json:"account_api_key"`
		RemoteAccountID json.RawMessage `json:"remote_account_id"`
		Email           string          `json:"email"`
		PlanType        string          `json:"plan_type"`
		PlanLabel       string          `json:"plan_label"`
		ProjectID       string          `json:"project_id"`
		AuthType        string          `json:"auth_type"`
		SubjectID       string          `json:"subject_id"`
		TokenExpiresAt  string          `json:"token_expires_at"`
	}
	err := json.Unmarshal([]byte(raw), &wire)
	remID, _ := parseFlexibleNonNegInt64(wire.RemoteAccountID)
	return Credentials{
		AccountAPIKey:   strings.TrimSpace(wire.AccountAPIKey),
		RemoteAccountID: remID,
		Email:           strings.TrimSpace(wire.Email),
		PlanType:        strings.TrimSpace(wire.PlanType),
		PlanLabel:       strings.TrimSpace(wire.PlanLabel),
		ProjectID:       strings.TrimSpace(wire.ProjectID),
		AuthType:        strings.TrimSpace(wire.AuthType),
		SubjectID:       strings.TrimSpace(wire.SubjectID),
		TokenExpiresAt:  strings.TrimSpace(wire.TokenExpiresAt),
	}, err
}

// AccountCredentials validates acc's type and parses its usable account_api_key.
func AccountCredentials(acc *pluginv1.Account) (Credentials, error) {
	if typ := acc.GetType(); !KnownAccountType(typ) {
		return Credentials{}, status.Errorf(codes.FailedPrecondition, "account %d: unsupported account type %q", acc.GetId(), typ)
	}
	c, err := ParseCredentials(acc.GetCredentialsJson())
	if err != nil {
		return c, status.Errorf(codes.InvalidArgument, "account %d: parse credentials: %v", acc.GetId(), err)
	}
	if c.AccountAPIKey == "" {
		return c, status.Errorf(codes.FailedPrecondition, "account %d has no account_api_key; authorize or bind an Antigravity Hub key first / 账号没有 account_api_key，请先完成授权或绑定密钥", acc.GetId())
	}
	return c, nil
}

// ResolveHubBaseURL returns the normalized Antigravity Hub base URL from settings.
func ResolveHubBaseURL(settings *hubcfg.Settings) (string, error) {
	if settings != nil && strings.TrimSpace(settings.HubBaseURL) != "" {
		norm, err := hubcfg.NormalizeBaseURL(settings.HubBaseURL)
		if err != nil {
			return "", status.Errorf(codes.InvalidArgument, "invalid hub_base_url in plugin settings: %v", err)
		}
		if norm != "" {
			return norm, nil
		}
	}
	return "", status.Error(codes.FailedPrecondition, "antigravity-hub base URL is not configured in plugin settings / 未在插件设置中配置 Antigravity Hub 服务地址")
}

func parseRemoteAccountView(accObj gjson.Result, fallbackRemoteID int64) RemoteAccountView {
	var view RemoteAccountView
	if accObj.IsObject() {
		_ = json.Unmarshal([]byte(accObj.Raw), &view)
	}
	remID := max(cmp.Or(accObj.Get("account_id").Int(), accObj.Get("id").Int(), view.RemoteAccountID, view.ID, fallbackRemoteID), 0)
	view.ID = remID
	view.RemoteAccountID = remID
	return view
}

func summaryFromRemoteView(v RemoteAccountView, nowUnix int64) AccountSummary {
	return AccountSummary{
		RemoteAccountID: v.RemoteAccountID,
		Email:           strings.TrimSpace(v.Email),
		PlanType:        strings.TrimSpace(v.PlanType),
		PlanLabel:       strings.TrimSpace(v.PlanLabel),
		ProjectID:       strings.TrimSpace(v.ProjectID),
		RemoteStatus:    strings.TrimSpace(v.Status),
		StatusReason:    strings.TrimSpace(v.StatusReason),
		BanCode:         strings.TrimSpace(v.BanCode),
		VerifyURL:       strings.TrimSpace(v.VerifyURL),
		AppealURL:       strings.TrimSpace(v.AppealURL),
		Egress:          v.Egress,
		FamilyGroup:     v.FamilyGroup,
		SessionActive:   v.SessionActive,
		UpdatedAt:       nowUnix,
	}
}

func credentialsFromRemoteView(v RemoteAccountView, key string) Credentials {
	return Credentials{
		AccountAPIKey:   strings.TrimSpace(key),
		RemoteAccountID: max(v.RemoteAccountID, 0),
		Email:           strings.TrimSpace(v.Email),
		PlanType:        strings.TrimSpace(v.PlanType),
		PlanLabel:       strings.TrimSpace(v.PlanLabel),
		ProjectID:       strings.TrimSpace(v.ProjectID),
		AuthType:        strings.TrimSpace(v.AuthType),
		SubjectID:       strings.TrimSpace(v.SubjectID),
		TokenExpiresAt:  strings.TrimSpace(v.TokenExpiresAt),
	}
}

func parseFlexibleNonNegInt64(raw json.RawMessage) (int64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, true
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err == nil {
		return max(n, 0), n >= 0
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, true
		}
		if parsed, pErr := strconv.ParseInt(s, 10, 64); pErr == nil && parsed >= 0 {
			return parsed, true
		}
	}
	return 0, false
}
