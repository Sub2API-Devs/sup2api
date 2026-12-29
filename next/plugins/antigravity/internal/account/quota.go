package account

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	maxQuotaResetUnix = 253402300799
	maxQuotaSnippet   = 200
)

var declaredWindowKeys = []string{"5h", "7d"}

type hubUsageWindow struct {
	Key         string          `json:"key"`
	UsedPercent *float64        `json:"used_percent"`
	ResetsAt    json.RawMessage `json:"resets_at"`
}

type hubUsagePayload struct {
	Windows   []hubUsageWindow `json:"windows"`
	PlanType  string           `json:"plan_type"`
	PlanLabel string           `json:"plan_label"`
	ProjectID string           `json:"project_id"`
	// PreflightBlocked: the hub refuses the account's traffic whatever the
	// windows say, e.g. for a banned peer in its Google One family group.
	PreflightBlocked bool `json:"preflight_blocked"`
}

// QuotaOutcome holds the parsed QuotaResult along with refreshed account plan metadata.
type QuotaOutcome struct {
	Result    *pluginv1.QuotaResult
	PlanType  string
	PlanLabel string
	ProjectID string
}

// BuildQuotaRequest constructs GET <hub_base_url>/api/v1/account/usage.
func BuildQuotaRequest(
	in *pluginv1.BuildQuotaRequestRequest,
	settings *hubcfg.Settings,
) (*pluginv1.BuildQuotaRequestResponse, error) {
	acc := in.GetAccount()
	if !KnownAccountType(acc.GetType()) {
		return nil, status.Errorf(codes.InvalidArgument, "unknown account type %q", acc.GetType())
	}
	c, err := AccountCredentials(acc)
	if err != nil {
		return nil, err
	}
	hubBase, err := ResolveHubBaseURL(settings)
	if err != nil {
		return nil, err
	}
	return &pluginv1.BuildQuotaRequestResponse{
		Method: http.MethodGet,
		Url:    hubBase + subhubclient.HubAccountUsagePath,
		Headers: map[string]string{
			"authorization": "Bearer " + c.AccountAPIKey,
			"accept":        "application/json",
		},
	}, nil
}

// ParseQuotaResponse parses GET <hub>/api/v1/account/usage into a QuotaOutcome.
func ParseQuotaResponse(in *pluginv1.ParseQuotaResponseRequest) QuotaOutcome {
	c, _ := ParseCredentials(in.GetAccount().GetCredentialsJson())
	st := in.GetStatus()
	switch {
	case st == 0:
		msg := textutil.Clip(strings.TrimSpace(subhubclient.RedactSecrets(in.GetTransportError(), c.AccountAPIKey)), maxQuotaSnippet)
		return QuotaOutcome{Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "cannot reach the usage endpoint / 无法连接用量接口: "+msg)}
	case st == http.StatusUnauthorized || st == http.StatusForbidden:
		return QuotaOutcome{Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED, usageFailureMessage(st, in.GetBody(), c.AccountAPIKey))}
	case st < 200 || st > 299:
		return QuotaOutcome{Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, usageFailureMessage(st, in.GetBody(), c.AccountAPIKey))}
	}

	raw := subhubclient.UnwrapData(in.GetBody())
	if len(raw) == 0 {
		raw = in.GetBody()
	}
	var u hubUsagePayload
	if err := json.Unmarshal(raw, &u); err != nil {
		msg := subhubclient.RedactSecrets(err.Error(), c.AccountAPIKey)
		return QuotaOutcome{Result: quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "unreadable usage response / 无法解析用量响应: "+msg)}
	}
	windows := buildQuotaWindows(u.Windows)
	return QuotaOutcome{
		Result:    &pluginv1.QuotaResult{Windows: windows, AutomaticState: quotaRecovery(windows, u.PreflightBlocked)},
		PlanType:  strings.TrimSpace(u.PlanType),
		PlanLabel: strings.TrimSpace(u.PlanLabel),
		ProjectID: strings.TrimSpace(u.ProjectID),
	}
}

// quotaRecovery lifts the disable for a used-up quota once every known window
// has room again. nil keeps the state: when no window is known, and while the
// hub blocks the account, which would be disabled again by its next request.
func quotaRecovery(windows []*pluginv1.QuotaWindow, preflightBlocked bool) *pluginv1.AccountAutomaticState {
	known := false
	for _, w := range windows {
		if w.GetUtilizationUnknown() {
			continue
		}
		if w.GetUtilization() >= 100 {
			return nil
		}
		known = true
	}
	if !known || preflightBlocked {
		return nil
	}
	return &pluginv1.AccountAutomaticState{
		Action:            pluginv1.AccountAutomaticState_ACTION_CLEAR,
		ClearReasonPrefix: subhubclient.ReasonAccountQuota,
	}
}

// ParseAndCacheQuotaResponse parses a quota response and refreshes the account's
// cached subscription summary (plan_type, plan_label, project_id, email) and binding.
func (s *Service) ParseAndCacheQuotaResponse(
	ctx context.Context,
	in *pluginv1.ParseQuotaResponseRequest,
) (*pluginv1.QuotaResult, error) {
	acc := in.GetAccount()
	id := acc.GetId()
	out := ParseQuotaResponse(in)
	if in.GetStatus() == http.StatusForbidden && id > 0 {
		s.recordQuotaForbiddenIssue(ctx, id, in.GetBody(), acc)
	}
	if out.Result.GetErrorType() != pluginv1.QuotaResult_ERROR_TYPE_UNSPECIFIED || id <= 0 {
		return out.Result, nil
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	hdrs := in.GetHeaders()
	if remID, err := strconv.ParseInt(hubcfg.LookupHeaderCI(hdrs, hubcfg.HeaderHubRemoteAccountID), 10, 64); err == nil && remID > 0 {
		s.StoreHubBinding(ctx, id, remID, creds.AccountAPIKey)
	}
	s.mergeUsageIntoSummaryCache(ctx, id, creds, hdrs, out)
	return out.Result, nil
}

func (s *Service) recordQuotaForbiddenIssue(ctx context.Context, id int64, body []byte, acc *pluginv1.Account) {
	e := subhubclient.ParseStandardError(body)
	if e.Code != subhubclient.CodeVerificationRequired && e.Code != subhubclient.CodeAccountBanned {
		return
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	_ = s.issues.SaveIssue(ctx, id, subhubclient.AccountIssue{
		Code:           e.Code,
		Message:        subhubclient.RedactSecrets(e.Message, creds.AccountAPIKey, s.settings().HubAPIKey),
		VerifyURL:      e.VerifyURL,
		AppealURL:      e.AppealURL,
		DetectedAtUnix: s.now().Unix(),
	})
}

func (s *Service) mergeUsageIntoSummaryCache(
	ctx context.Context,
	id int64,
	creds Credentials,
	hdrs map[string]string,
	out QuotaOutcome,
) {
	cur := s.peekCachedSummary(ctx, id)
	hdrEmail := hubcfg.LookupHeaderCI(hdrs, hubcfg.HeaderHubEmail)
	hdrPlan := hubcfg.LookupHeaderCI(hdrs, hubcfg.HeaderHubPlanType)
	cur.Email = cmp.Or(hdrEmail, cur.Email, creds.Email)
	cur.PlanType = cmp.Or(out.PlanType, hdrPlan, cur.PlanType, creds.PlanType)
	cur.PlanLabel = cmp.Or(out.PlanLabel, cur.PlanLabel, creds.PlanLabel)
	cur.ProjectID = cmp.Or(out.ProjectID, cur.ProjectID, creds.ProjectID)
	cur.UpdatedAt = s.now().Unix()
	if cur.known() {
		s.StoreSummary(ctx, id, cur)
	}
}

func buildQuotaWindows(items []hubUsageWindow) []*pluginv1.QuotaWindow {
	var out []*pluginv1.QuotaWindow
	for _, item := range items {
		key := strings.ToLower(strings.TrimSpace(item.Key))
		if key != "5h" && key != "7d" {
			continue
		}
		w := &pluginv1.QuotaWindow{Key: key, ResetsAtUnix: parseResetTimestampUnix(item.ResetsAt)}
		if v := item.UsedPercent; v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0 {
			w.Utilization = *v
		} else {
			w.UtilizationUnknown = true
		}
		out = upsertQuotaWindow(out, w)
	}
	for _, key := range declaredWindowKeys {
		if !hasQuotaWindow(out, key) {
			out = append(out, &pluginv1.QuotaWindow{Key: key, UtilizationUnknown: true})
		}
	}
	return out
}

func upsertQuotaWindow(list []*pluginv1.QuotaWindow, w *pluginv1.QuotaWindow) []*pluginv1.QuotaWindow {
	for i, existing := range list {
		if existing.Key == w.Key {
			if preferWindow(w, existing) {
				list[i] = w
			}
			return list
		}
	}
	return append(list, w)
}

func preferWindow(a, b *pluginv1.QuotaWindow) bool {
	if a.UtilizationUnknown != b.UtilizationUnknown {
		return !a.UtilizationUnknown
	}
	if a.Utilization != b.Utilization {
		return a.Utilization > b.Utilization
	}
	return a.ResetsAtUnix > b.ResetsAtUnix
}

func hasQuotaWindow(list []*pluginv1.QuotaWindow, key string) bool {
	for _, w := range list {
		if w.Key == key {
			return true
		}
	}
	return false
}

func parseResetTimestampUnix(raw json.RawMessage) int64 {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		s = strings.TrimSpace(s)
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, s); err == nil && t.Unix() > 0 && t.Unix() <= maxQuotaResetUnix {
				return t.Unix()
			}
		}
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return normalizeUnixFloat(n)
		}
		return 0
	}
	var n float64
	if json.Unmarshal(trimmed, &n) == nil {
		return normalizeUnixFloat(n)
	}
	return 0
}

func normalizeUnixFloat(n float64) int64 {
	if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 {
		return 0
	}
	if n > 1e11 {
		n /= 1000
	}
	if n <= 0 || n > maxQuotaResetUnix {
		return 0
	}
	return int64(n)
}

func usageFailureMessage(st int32, body []byte, secrets ...string) string {
	_, msg := subhubclient.ExtractError(body)
	detail := textutil.Clip(strings.TrimSpace(subhubclient.RedactSecrets(cmp.Or(msg, string(body)), secrets...)), maxQuotaSnippet)
	if detail == "" {
		return fmt.Sprintf("usage endpoint returned HTTP %d / 用量接口返回 HTTP %d", st, st)
	}
	return fmt.Sprintf("HTTP %d: %s", st, detail)
}

func quotaError(typ pluginv1.QuotaResult_ErrorType, msg string) *pluginv1.QuotaResult {
	return &pluginv1.QuotaResult{ErrorType: typ, ErrorMessage: msg}
}
