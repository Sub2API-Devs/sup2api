package account

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// IssueSummaryPath returns pending verification / ban issues for account rows.
	IssueSummaryPath = "/issue/summary"
	// IssueProbePath probes an account via antigravity-hub and restores scheduling on success.
	IssueProbePath = "/issue/probe"

	hubAccountTestPath = "/api/v1/account/test"
)

// IssueSummaryResponse answers POST /issue/summary.
type IssueSummaryResponse struct {
	Accounts map[string]subhubclient.AccountIssue `json:"accounts"`
}

// IssueProbeRequest is the JSON body of POST /issue/probe.
type IssueProbeRequest struct {
	AccountID int64  `json:"account_id"`
	Model     string `json:"model,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
}

// HubProbeResult mirrors antigravity-hub's POST /api/v1/account/test data object.
type HubProbeResult struct {
	OK            bool   `json:"ok"`
	Status        string `json:"status,omitempty"`
	StatusCode    int    `json:"status_code,omitempty"`
	Transport     string `json:"transport,omitempty"`
	Model         string `json:"model,omitempty"`
	ResponseModel string `json:"response_model,omitempty"`
	LatencyMs     int64  `json:"latency_ms,omitempty"`
	OutputText    string `json:"output_text,omitempty"`
	InputTokens   int64  `json:"input_tokens,omitempty"`
	OutputTokens  int64  `json:"output_tokens,omitempty"`
	PlanType      string `json:"plan_type,omitempty"`
	PlanLabel     string `json:"plan_label,omitempty"`
	ProjectID     string `json:"project_id,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	Message       string `json:"message,omitempty"`
	VerifyURL     string `json:"verify_url,omitempty"`
	AppealURL     string `json:"appeal_url,omitempty"`
}

// IssueProbeResponse answers POST /issue/probe.
type IssueProbeResponse struct {
	Restored bool                       `json:"restored"`
	Status   string                     `json:"status"`
	Issue    *subhubclient.AccountIssue `json:"issue"`
	Probe    HubProbeResult             `json:"probe"`
	Message  string                     `json:"message"`
}

// HandleIssueSummary serves POST /issue/summary, combining AccountIssueStore
// entries with any verification/appeal URLs present in remote account summaries.
func (s *Service) HandleIssueSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	ids, bad := s.validateBatchReadRequest(ctx, req)
	if bad != nil {
		return bad, nil
	}
	if len(ids) == 0 {
		return pluginsdk.DataResponse(IssueSummaryResponse{Accounts: map[string]subhubclient.AccountIssue{}}), nil
	}
	localIssues, err := s.issues.GetIssuesMany(ctx, ids)
	if err != nil && len(localIssues) == 0 {
		return pluginsdk.Unavailable("read account issues / 读取账号异常信息失败: " + err.Error()), nil
	}
	out := make(map[string]subhubclient.AccountIssue, len(localIssues))
	var missing []int64
	for _, id := range ids {
		if iss, ok := localIssues[id]; ok && iss.Code != "" {
			out[accountKey(id)] = iss
		} else if id > 0 {
			missing = append(missing, id)
		}
	}
	s.supplementIssuesFromSummaries(ctx, missing, out)
	return pluginsdk.DataResponse(IssueSummaryResponse{Accounts: out}), nil
}

func (s *Service) supplementIssuesFromSummaries(
	ctx context.Context,
	missing []int64,
	out map[string]subhubclient.AccountIssue,
) {
	if len(missing) == 0 {
		return
	}
	sums, _ := s.summaries.Load().GetMany(ctx, missing)
	nowUnix := s.now().Unix()
	for _, id := range missing {
		if iss, ok := issueFromRemoteSummary(sums[id], nowUnix); ok {
			out[accountKey(id)] = iss
		}
	}
}

func issueFromRemoteSummary(sum AccountSummary, nowUnix int64) (subhubclient.AccountIssue, bool) {
	verifyURL := cleanIssueURL(sum.VerifyURL)
	appealURL := cleanIssueURL(sum.AppealURL)
	st := strings.ToLower(strings.TrimSpace(sum.RemoteStatus))
	switch {
	case appealURL != "" || st == "banned" || st == subhubclient.CodeAccountBanned || strings.TrimSpace(sum.BanCode) != "":
		msg := cmp.Or(strings.TrimSpace(sum.StatusReason), strings.TrimSpace(sum.BanCode))
		return subhubclient.AccountIssue{
			Code:           subhubclient.CodeAccountBanned,
			Message:        msg,
			VerifyURL:      verifyURL,
			AppealURL:      appealURL,
			DetectedAtUnix: cmp.Or(sum.UpdatedAt, nowUnix),
		}, true
	case verifyURL != "" || st == subhubclient.CodeVerificationRequired:
		return subhubclient.AccountIssue{
			Code:           subhubclient.CodeVerificationRequired,
			Message:        strings.TrimSpace(sum.StatusReason),
			VerifyURL:      verifyURL,
			AppealURL:      appealURL,
			DetectedAtUnix: cmp.Or(sum.UpdatedAt, nowUnix),
		}, true
	default:
		return subhubclient.AccountIssue{}, false
	}
}

func cleanIssueURL(raw string) string {
	s := strings.TrimSpace(raw)
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return s
}

// HandleIssueProbe serves POST /issue/probe: runs a live model probe via
// antigravity-hub POST /api/v1/account/test and lifts automatic verification or
// ban disables when data.ok is true.
func (s *Service) HandleIssueProbe(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	if s.host() == nil {
		return errNotReady(), nil
	}
	var in IssueProbeRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	if in.AccountID <= 0 {
		return pluginsdk.BadRequest("account_id", "required", "account_id is required / 缺少 account_id"), nil
	}
	if !hubcfg.IsValidHeaderValue(strings.TrimSpace(in.Model)) {
		return pluginsdk.BadRequest("model", "pattern", "model must not contain control characters / model 不能包含控制字符"), nil
	}
	if denied := s.checkAccountUpdateScope(ctx, req, in.AccountID); denied != nil {
		return denied, nil
	}
	acc, bad := s.loadLocalAccount(ctx, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	acctKey := subhubclient.CleanSecret(creds.AccountAPIKey)
	if acctKey == "" {
		return pluginsdk.ErrorResponse(
			http.StatusConflict,
			"missing_account_key",
			"this account has no bound Antigravity Hub key (agh_ak_...); re-authorize it first / 该账号没有绑定有效的 Antigravity Hub 单号密钥（agh_ak_...），请先重新授权",
		), nil
	}
	hubBase, urlErr := hubcfg.NormalizeBaseURL(s.settings().HubBaseURL)
	if urlErr != nil || hubBase == "" {
		return flowError("hub_not_configured", "configure Antigravity Hub service URL in plugin settings first / 请先在插件设置中配置 Antigravity Hub 服务地址"), nil
	}
	return s.executeIssueProbe(ctx, in, acc, hubBase, acctKey), nil
}

func (s *Service) executeIssueProbe(
	ctx context.Context,
	in IssueProbeRequest,
	acc *pluginv1.Account,
	hubBase, acctKey string,
) *pluginv1.HTTPResponse {
	payload := map[string]any{}
	putTrimmed(payload, "model", in.Model)
	putTrimmed(payload, "prompt", in.Prompt)

	hubKey := subhubclient.CleanSecret(s.settings().HubAPIKey)
	r, err := s.fetchHubJSON(ctx, http.MethodPost, hubBase+hubAccountTestPath, acctKey, payload)
	if failResp := hubFailure(r, err, acctKey, hubKey); failResp != nil {
		return failResp
	}
	var probe HubProbeResult
	data := subhubclient.UnwrapData(r.GetBody())
	if len(data) == 0 || json.Unmarshal(data, &probe) != nil {
		return upstreamError("upstream_error", "Antigravity Hub returned an invalid probe response / Antigravity Hub 返回了无法解析的探活响应")
	}
	probe.Message = subhubclient.RedactSecrets(strings.TrimSpace(probe.Message), acctKey, hubKey)
	curIssue, hasIssue, _ := s.issues.GetIssue(ctx, in.AccountID)

	if probe.OK {
		return s.handleProbeSuccess(ctx, in.AccountID, acc, curIssue, hasIssue, probe)
	}
	if probe.ErrorCode == subhubclient.CodeVerificationRequired || probe.ErrorCode == subhubclient.CodeAccountBanned {
		return s.handleProbePersistentIssue(ctx, in.AccountID, acc, curIssue, hasIssue, probe)
	}
	msg := cmp.Or(probe.Message, "probe failed due to a temporary upstream or proxy error; account state was kept unchanged / 探活遇到临时上游或代理错误，已保留原状态不变")
	return pluginsdk.DataResponse(IssueProbeResponse{
		Restored: false,
		Status:   accountStatus(acc),
		Issue:    issuePtr(curIssue, hasIssue),
		Probe:    probe,
		Message:  msg,
	})
}

func (s *Service) handleProbeSuccess(
	ctx context.Context,
	accountID int64,
	acc *pluginv1.Account,
	curIssue subhubclient.AccountIssue,
	hasIssue bool,
	probe HubProbeResult,
) *pluginv1.HTTPResponse {
	prefix := s.chooseClearPrefix(ctx, accountID, curIssue, hasIssue)
	resp, err := s.clearAutoDisableOnProbe(ctx, accountID, prefix)
	if err != nil {
		return pluginsdk.Unavailable("restore account state / 恢复账号状态失败: " + err.Error())
	}
	_ = s.gate.ClearAccount(ctx, accountID)
	s.clearSummaryIssueLinks(ctx, accountID, probe)

	newStatus := cmp.Or(strings.TrimSpace(resp.GetStatus()), accountStatus(acc))
	restored := newStatus == "active"
	var remPtr *subhubclient.AccountIssue
	msg := "Verification probe succeeded and the account is active again / 验证探活通过，账号已恢复正常上线调度"
	if !restored {
		if rem, ok, _ := s.issues.GetIssue(ctx, accountID); ok && rem.Code != "" {
			remPtr = &rem
		}
		msg = "Probe succeeded, but the account remains inactive due to manual disable or another limit / 探活已通过，但账号仍因管理员手动停用或其他限制保持未启用状态"
	}
	return pluginsdk.DataResponse(IssueProbeResponse{
		Restored: restored,
		Status:   newStatus,
		Issue:    remPtr,
		Probe:    probe,
		Message:  msg,
	})
}

func (s *Service) clearAutoDisableOnProbe(
	ctx context.Context,
	accountID int64,
	primaryPrefix string,
) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	resp, err := s.issues.ClearIssueAndRestore(ctx, accountID, primaryPrefix)
	if err != nil || strings.TrimSpace(resp.GetStatus()) != "auto_disabled" {
		return resp, err
	}
	for _, candidate := range pluginAutoDisablePrefixes {
		if candidate == "" || candidate == primaryPrefix {
			continue
		}
		resp, err = s.issues.ClearIssueAndRestore(ctx, accountID, candidate)
		if err != nil || strings.TrimSpace(resp.GetStatus()) != "auto_disabled" {
			return resp, err
		}
	}
	return resp, nil
}

func (s *Service) chooseClearPrefix(
	ctx context.Context,
	accountID int64,
	curIssue subhubclient.AccountIssue,
	hasIssue bool,
) string {
	if hasIssue && curIssue.Code == subhubclient.CodeAccountBanned {
		return subhubclient.ReasonAccountBanned
	}
	if !hasIssue {
		sum := s.peekCachedSummary(ctx, accountID)
		if iss, ok := issueFromRemoteSummary(sum, s.now().Unix()); ok && iss.Code == subhubclient.CodeAccountBanned {
			return subhubclient.ReasonAccountBanned
		}
	}
	return subhubclient.ReasonVerificationRequired
}

func (s *Service) clearSummaryIssueLinks(ctx context.Context, accountID int64, probe HubProbeResult) {
	sum := s.peekCachedSummary(ctx, accountID)
	sum.VerifyURL = ""
	sum.AppealURL = ""
	sum.BanCode = ""
	sum.StatusReason = ""
	sum.RemoteStatus = "active"
	sum.PlanType = cmp.Or(strings.TrimSpace(probe.PlanType), sum.PlanType)
	sum.PlanLabel = cmp.Or(strings.TrimSpace(probe.PlanLabel), sum.PlanLabel)
	sum.ProjectID = cmp.Or(strings.TrimSpace(probe.ProjectID), sum.ProjectID)
	sum.UpdatedAt = s.now().Unix()
	if sum.known() {
		s.StoreSummary(ctx, accountID, sum)
	} else {
		s.DeleteSummary(ctx, accountID)
	}
}

func (s *Service) handleProbePersistentIssue(
	ctx context.Context,
	accountID int64,
	acc *pluginv1.Account,
	curIssue subhubclient.AccountIssue,
	hasIssue bool,
	probe HubProbeResult,
) *pluginv1.HTTPResponse {
	verifyURL := strings.TrimSpace(probe.VerifyURL)
	appealURL := strings.TrimSpace(probe.AppealURL)
	if hasIssue && curIssue.Code == probe.ErrorCode {
		verifyURL = cmp.Or(verifyURL, curIssue.VerifyURL)
		appealURL = cmp.Or(appealURL, curIssue.AppealURL)
	}
	msg := cmp.Or(probe.Message, defaultIssueMessage(probe.ErrorCode))
	toSave := subhubclient.AccountIssue{
		Code:           probe.ErrorCode,
		Message:        msg,
		VerifyURL:      verifyURL,
		AppealURL:      appealURL,
		DetectedAtUnix: s.now().Unix(),
	}
	_ = s.issues.SaveIssue(ctx, accountID, toSave)
	saved, okSaved, _ := s.issues.GetIssue(ctx, accountID)
	if !okSaved {
		saved = toSave
		okSaved = true
	}
	return pluginsdk.DataResponse(IssueProbeResponse{
		Restored: false,
		Status:   accountStatus(acc),
		Issue:    issuePtr(saved, okSaved),
		Probe:    probe,
		Message:  msg,
	})
}

func defaultIssueMessage(code string) string {
	if code == subhubclient.CodeAccountBanned {
		return "Upstream account is still banned / 上游账号仍处于封禁状态"
	}
	return "Upstream account still requires verification / 上游账号仍需完成二次验证"
}

func accountStatus(acc *pluginv1.Account) string {
	return cmp.Or(strings.TrimSpace(acc.GetProperties().GetStatus()), "active")
}

func issuePtr(iss subhubclient.AccountIssue, ok bool) *subhubclient.AccountIssue {
	if !ok || iss.Code == "" {
		return nil
	}
	cp := iss
	return &cp
}
