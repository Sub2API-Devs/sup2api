package usage

import (
	"encoding/json"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/perm"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// Record is the list view of a usage_logs row.
type Record struct {
	ID                    int64           `json:"id"`
	RequestID             string          `json:"request_id"`
	ClientRequestID       string          `json:"client_request_id"` // client X-Request-Id; shown to its owner too
	CreatedAt             time.Time       `json:"created_at"`
	UserID                int64           `json:"user_id"`
	UserEmail             string          `json:"user_email,omitempty"`
	APIKeyID              int64           `json:"api_key_id"`
	APIKeyName            string          `json:"api_key_name,omitempty"`
	ClientIP              string          `json:"client_ip"`
	GroupID               int64           `json:"group_id"`
	GroupName             string          `json:"group_name,omitempty"`
	AccountID             *int64          `json:"account_id"`
	AccountName           string          `json:"account_name,omitempty"`
	PluginKey             string          `json:"plugin_key"`
	Platform              string          `json:"platform"`
	Protocol              string          `json:"protocol"`
	AccountType           string          `json:"account_type"`
	UpstreamProtocol      string          `json:"upstream_protocol"`
	Endpoint              string          `json:"endpoint"`
	Model                 string          `json:"model"`
	UpstreamModel         string          `json:"upstream_model"`
	Stream                bool            `json:"stream"`
	StatusCode            int             `json:"status_code"`
	Success               bool            `json:"success"`
	ErrorType             string          `json:"error_type"`
	ErrorMessage          string          `json:"error_message"`
	Attempts              int             `json:"attempts"`
	InputTokens           int64           `json:"input_tokens"`
	OutputTokens          int64           `json:"output_tokens"`
	CacheReadTokens       int64           `json:"cache_read_tokens"`
	CacheCreationTokens   int64           `json:"cache_creation_tokens"`
	CacheCreation1hTokens int64           `json:"cache_creation_1h_tokens"`
	ImageInputTokens      int64           `json:"image_input_tokens"`  // image share of input_tokens (CONTRACTS §118)
	ImageOutputTokens     int64           `json:"image_output_tokens"` // image share of output_tokens
	TotalCost             decimal.Decimal `json:"total_cost"`
	RateMultiplier        decimal.Decimal `json:"rate_multiplier"`
	BillingStatus         string          `json:"billing_status"`
	BillingMode           string          `json:"billing_mode"`
	MatchedTier           string          `json:"matched_tier"`
	LatencyMs             int             `json:"latency_ms"`
	FirstTokenMs          int             `json:"first_token_ms"`
	UploadMs              int             `json:"upload_ms"`
	StickyHit             bool            `json:"sticky_hit"`
	// Conversion is usage_logs.conversion (CONTRACTS §88): how the core
	// converted the request, null when native and nothing was refused.
	// Hidden from self-service views like upstream_protocol.
	Conversion json.RawMessage `json:"conversion"`
	// AttemptTrail is each upstream attempt of a request that took more
	// than one (anomalies.attempts, CONTRACTS §98), shaped for the caller
	// (shapeTrail); null for a request sent once and for a row from before
	// the trail. Only a detail names the accounts.
	AttemptTrail json.RawMessage `json:"attempt_trail"`
	// AnswerSource is who produced the answer the request was served with:
	// core.AnswerSourcePlugin when the account type's plugin wrote it
	// (anomalies.answer, CONTRACTS §153), else core.AnswerSourcePassthrough.
	// Hidden from self-service views like upstream_protocol.
	AnswerSource string `json:"answer_source,omitempty"`
	// SourcePlugin is the key of the plugin that made the request outside
	// the gateway (an account probe, CONTRACTS §163), "" for a gateway
	// request. Such a record has no user and is free.
	SourcePlugin string `json:"source_plugin"`
	// StandardCost is the cost at the global price (standardCost). The
	// export reads it.
	StandardCost decimal.Decimal `json:"-"`
}

// PriceRef identifies the price rule used for a record.
type PriceRef struct {
	ID     int64  `json:"id"`
	Model  string `json:"model"`
	Source string `json:"source"` // manual | sync
}

// Detail is the full view of one record.
type Detail struct {
	Record
	PluginVersion string          `json:"plugin_version"`
	Metrics       json.RawMessage `json:"metrics"`
	StickyRule    string          `json:"sticky_rule"`
	HookDecisions json.RawMessage `json:"hook_decisions"`
	PriceID       *int64          `json:"price_id"`
	Price         *PriceRef       `json:"price,omitempty"`
	ExprHash      string          `json:"expr_hash"`
	BillingDetail json.RawMessage `json:"billing_detail"`
	// Anomalies are the observability markers of the row
	// (usage_logs.anomalies, core.Anomaly*): the upstream answered in an
	// undeclared shape, a plugin was asked for the usage and did not answer,
	// the core gave up reconciling a pre-charged row. '{}' is the normal
	// case. Hidden from self-service views: every one of them is a statement
	// about the upstream side of the request.
	Anomalies json.RawMessage `json:"anomalies,omitempty"`
	// PluginDetail is what the plugin said about the upstream response
	// (usage_logs.plugin_detail, CONTRACTS §25.3). Hidden from self-service
	// views like the other upstream-side fields: it is written by the plugin
	// that talked to the upstream, about the upstream.
	PluginDetail json.RawMessage `json:"plugin_detail,omitempty"`
	// Settlement is the pre-charged entry this row is waiting on, or the one
	// it ended up with (CONTRACTS §25.4); absent for the ordinary request
	// whose usage was final when its response ended. Hidden from
	// self-service views like the rest of the upstream side.
	Settlement *Settlement `json:"settlement,omitempty"`
	LedgerID   *int64      `json:"ledger_id"`
	UserAgent  string      `json:"user_agent"`
	NodeID     string      `json:"node_id"`
}

// RegisterRoutes mounts the usage console API.
func (s *Service) RegisterRoutes(r *httpapi.Router) {
	r.Perm("GET", "/me/usage", perm.UsageSelfRead, s.myUsage)
	r.Perm("GET", "/me/usage/summary", perm.UsageSelfRead, s.mySummary)
	r.Perm("GET", "/me/usage/overview", perm.UsageSelfRead, s.myOverview)
	r.Perm("GET", "/me/usage/realtime", perm.UsageSelfRead, s.myRealtime)
	r.Perm("GET", "/me/usage/:id", perm.UsageSelfRead, s.myUsageDetail)
	r.Perm("GET", "/usage", perm.UsageAllRead, s.allUsage)
	r.Perm("GET", "/usage/summary", perm.UsageAllRead, s.summary)
	r.Perm("GET", "/usage/overview", perm.UsageAllRead, s.allOverview)
	r.Perm("GET", "/usage/live", perm.UsageAllRead, s.allLive)
	r.Perm("GET", "/usage/realtime", perm.UsageAllRead, s.allRealtime)
	r.Perm("GET", "/usage/export", perm.UsageAllRead, s.allExport)
	r.Perm("GET", "/me/usage/export", perm.UsageSelfRead, s.myExport)
	r.Perm("GET", "/usage/:id", perm.UsageAllRead, s.usageDetail)
	// The account side (CONTRACTS §103.5): the records of the accounts in
	// the caller's usage:account:read scope, allowlisted fields only.
	r.PermScoped("GET", "/account-usage", s.accountUsage, perm.UsageAccountRead)
	r.PermScoped("GET", "/account-usage/summary", s.accountSummary, perm.UsageAccountRead)
	r.PermScoped("GET", "/account-usage/overview", s.accountOverview, perm.UsageAccountRead)
	r.PermScoped("GET", "/account-usage/realtime", s.accountRealtime, perm.UsageAccountRead)
	r.PermScoped("GET", "/account-usage/export", s.accountExport, perm.UsageAccountRead)
	r.PermScoped("GET", "/account-usage/:id", s.accountUsageDetail, perm.UsageAccountRead)
	// The manual way out of the abandon policy (§25.4). Both move money, so
	// they get their own permission rather than riding on usage:all:read.
	r.Perm("POST", "/usage/:id/reconcile", perm.UsageSettle, s.retryReconcile)
	r.Perm("POST", "/usage/:id/refund", perm.UsageSettle, s.refundAbandoned)
	r.Perm("POST", "/usage/:id/rebill", perm.UsageSettle, s.rebill)
	r.Perm("GET", "/settings/reconcile", perm.SettingsRead, s.getReconcileSettings)
	r.Perm("PUT", "/settings/reconcile", perm.SettingsManage, s.putReconcileSettings)
}

const recordColumns = `u.id, u.request_id, u.client_request_id, u.created_at, u.user_id, COALESCE(us.email, ''), u.api_key_id,
	COALESCE(k.name, ''), u.group_id, COALESCE(g.name, ''), u.account_id, COALESCE(a.name, ''), u.plugin_key,
	u.platform, u.protocol, u.account_type, u.upstream_protocol, u.endpoint, u.model, u.upstream_model, u.stream,
	u.status_code, u.success,
	u.error_type, u.error_message, u.attempts, u.input_tokens, u.output_tokens, u.cache_read_tokens,
	u.cache_creation_tokens, u.cache_creation_1h_tokens, u.image_input_tokens, u.image_output_tokens, u.total_cost, u.rate_multiplier, u.billing_status,
	u.billing_mode, u.matched_tier, u.latency_ms, u.first_token_ms, u.upload_ms, u.sticky_hit, u.client_ip, u.conversion,
	CASE WHEN u.attempts > 1 THEN u.anomalies->>'` + core.AnomalyAttempts + `' END,
	CASE WHEN jsonb_exists(u.anomalies, '` + core.AnomalyAnswer + `') THEN '` + core.AnswerSourcePlugin + `' ELSE '` + core.AnswerSourcePassthrough + `' END, ` + standardCost + `,
	u.source_plugin`

const recordJoins = `LEFT JOIN users us ON us.id = u.user_id
	LEFT JOIN api_keys k ON k.id = u.api_key_id
	LEFT JOIN groups g ON g.id = u.group_id
	LEFT JOIN accounts a ON a.id = u.account_id`

func (r *Record) scanTargets() []any {
	return []any{&r.ID, &r.RequestID, &r.ClientRequestID, &r.CreatedAt, &r.UserID, &r.UserEmail, &r.APIKeyID, &r.APIKeyName,
		&r.GroupID, &r.GroupName, &r.AccountID, &r.AccountName, &r.PluginKey, &r.Platform, &r.Protocol,
		&r.AccountType, &r.UpstreamProtocol,
		&r.Endpoint, &r.Model, &r.UpstreamModel, &r.Stream, &r.StatusCode, &r.Success, &r.ErrorType,
		&r.ErrorMessage, &r.Attempts, &r.InputTokens, &r.OutputTokens, &r.CacheReadTokens,
		&r.CacheCreationTokens, &r.CacheCreation1hTokens, &r.ImageInputTokens, &r.ImageOutputTokens, &r.TotalCost, &r.RateMultiplier, &r.BillingStatus,
		&r.BillingMode, &r.MatchedTier, &r.LatencyMs, &r.FirstTokenMs, &r.UploadMs, &r.StickyHit, &r.ClientIP, (*store.Bytes)(&r.Conversion),
		(*store.Bytes)(&r.AttemptTrail), &r.AnswerSource, &r.StandardCost, &r.SourcePlugin}
}

// recordQuery selects the records f keeps, newest first.
func recordQuery(db *gorm.DB, f store.Conds) *gorm.DB {
	return db.Table("usage_logs u").Select(recordColumns).Joins(recordJoins).Scopes(f.Scope()).
		Order("u.created_at DESC, u.id DESC")
}

// scanRecords reads the records q selects (recordQuery).
func scanRecords(q *gorm.DB) ([]Record, error) {
	rows, err := q.Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Record{}
	for rows.Next() {
		var r Record
		if err := rows.Scan(r.scanTargets()...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
