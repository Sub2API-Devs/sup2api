package account

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	accountRequestTimeout = 30 * time.Second
	resetLockTTL          = 2*accountRequestTimeout + 30*time.Second
	usageRetryMargin      = 8 * time.Second

	outcomeReset           = "reset"
	outcomeAlreadyRedeemed = "already_redeemed"
	outcomeNothingToReset  = "nothing_to_reset"
	outcomeNoCredit        = "no_credit"
)

// ResetCreditsRequest is the body of POST /reset-credits/list.
type ResetCreditsRequest struct {
	AccountID int64 `json:"account_id"`
}

// ResetCredit represents one official rate-limit reset credit entry.
type ResetCredit struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Status      string `json:"status"`
	GrantedAt   int64  `json:"granted_at"`
	ExpiresAt   *int64 `json:"expires_at"`
}

// ResetCreditsResponse answers POST /reset-credits/list.
type ResetCreditsResponse struct {
	AvailableCount int           `json:"available_count"`
	Credits        []ResetCredit `json:"credits"`
}

// ResetConsumeRequest is the body of POST /reset-credits/consume.
type ResetConsumeRequest struct {
	AccountIDs []int64 `json:"account_ids"`
	CreditID   string  `json:"credit_id"`
}

// ResetConsumeResponse answers POST /reset-credits/consume.
type ResetConsumeResponse struct {
	Outcome         string `json:"outcome"`
	WindowsReset    int    `json:"windows_reset"`
	AccountRestored bool   `json:"account_restored"`
	UsageRefreshed  bool   `json:"usage_refreshed"`
	UsageError      string `json:"usage_error,omitempty"`
}

type consumeBody struct {
	RedeemRequestID string `json:"redeem_request_id"`
	CreditID        string `json:"credit_id,omitempty"`
}

// ResetLockName returns the per-account cluster lock name for spending a reset credit.
func ResetLockName(id int64) string {
	return "codex-reset:" + strconv.FormatInt(id, 10)
}

// HandleResetList fetches and caches an account's official rate-limit reset credits via codex-hub.
func (s *Service) HandleResetList(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in ResetCreditsRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	if in.AccountID <= 0 {
		return pluginsdk.BadRequest("account_id", "required", "account_id is required / 缺少 account_id"), nil
	}
	acc, c, bad := s.resetAccount(ctx, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	r, bad := s.sendHubAccountRequest(ctx, acc, c, http.MethodGet, HubResetCreditsPath, nil)
	if bad != nil {
		return bad, nil
	}
	list, err := ParseResetCredits(r.GetBody())
	if err != nil {
		return upstreamError("upstream_error", "unreadable reset credits answer / 无法解析重置次数响应: "+err.Error()), nil
	}
	s.StoreResetCount(ctx, in.AccountID, list.AvailableCount)
	return pluginsdk.DataResponse(list), nil
}

// HandleResetConsume spends one reset credit under a per-account cluster lock via codex-hub.
func (s *Service) HandleResetConsume(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in ResetConsumeRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	if len(in.AccountIDs) != 1 || in.AccountIDs[0] <= 0 {
		return pluginsdk.BadRequest("account_ids", "count", "name exactly one account: a reset is used one account at a time / 只能指定一个账号：重置次数一次只对一个账号使用"), nil
	}
	id := in.AccountIDs[0]
	acc, c, bad := s.resetAccount(ctx, id)
	if bad != nil {
		return bad, nil
	}
	lock, ok, err := s.host().Locks().TryAcquire(ctx, ResetLockName(id), resetLockTTL)
	if err != nil {
		s.log().Warn("codex: lock the account for a reset", "account_id", id, "error", err.Error())
		return pluginsdk.Unavailable("lock the account / 锁定账号失败: " + err.Error()), nil
	}
	if !ok {
		return pluginsdk.ErrorResponse(http.StatusConflict, "busy", "a reset of this account is already running; wait for it / 该账号正在使用重置次数，请等待其完成"), nil
	}
	defer s.hub.Release(ctx, lock)

	outcome, windows, availCount, bad := s.consumeReset(ctx, acc, c, strings.TrimSpace(in.CreditID))
	if bad != nil {
		return bad, nil
	}
	switch outcome {
	case outcomeNothingToReset:
		return pluginsdk.ErrorResponse(http.StatusConflict, outcomeNothingToReset, "No usage window can be reset right now; no reset was used / 当前没有可重置的用量窗口，未消耗次数"), nil
	case outcomeNoCredit:
		return pluginsdk.ErrorResponse(http.StatusConflict, outcomeNoCredit, "The account has no reset left / 账号没有剩余重置次数"), nil
	}
	if outcome != outcomeReset && outcome != outcomeAlreadyRedeemed {
		s.DeleteResetCount(ctx, id)
		return upstreamError("upstream_error", "unknown reset outcome / 未知的重置结果: "+strconv.Quote(textutil.Clip(outcome, 64))), nil
	}
	if availCount != nil {
		s.StoreResetCount(ctx, id, *availCount)
	} else {
		s.DeleteResetCount(ctx, id)
	}
	s.clearObservedWindows(id)
	out := ResetConsumeResponse{Outcome: outcome, WindowsReset: windows}
	out.UsageError = s.RefreshUsage(ctx, id)
	out.UsageRefreshed = out.UsageError == ""
	if out.UsageRefreshed {
		out.AccountRestored = s.activeAfterReset(ctx, id)
	} else {
		out.AccountRestored = s.restoreAccount(ctx, id)
	}
	return pluginsdk.DataResponse(out), nil
}

func (s *Service) activeAfterReset(ctx context.Context, id int64) bool {
	active := s.accountActive(ctx, id)
	for _, d := range s.UsageRetryDelays {
		if active {
			break
		}
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < d+usageRetryMargin {
			break
		}
		if !sleepWithCtx(ctx, d) {
			break
		}
		if msg := s.RefreshUsage(ctx, id); msg != "" {
			s.log().Warn("codex: read the usage again after a reset", "account_id", id, "error", msg)
			break
		}
		active = s.accountActive(ctx, id)
	}
	return active
}

func (s *Service) accountActive(ctx context.Context, id int64) bool {
	a, err := s.host().Account(ctx, id)
	if err != nil {
		s.log().Warn("codex: read the account after a reset", "account_id", id, "error", err.Error())
		return false
	}
	return a.GetProperties().GetStatus() == "active"
}

func (s *Service) consumeReset(ctx context.Context, acc *pluginv1.Account, c Credentials, creditID string) (outcome string, windows int, availCount *int, bad *pluginv1.HTTPResponse) {
	body, _ := json.Marshal(consumeBody{RedeemRequestID: codexprim.NewUUIDv4(), CreditID: creditID})
	r, bad := s.sendHubAccountRequest(ctx, acc, c, http.MethodPost, HubResetConsumePath, body)
	if r != nil && r.GetStatus() == 0 {
		s.log().Warn("codex: reset consume transport failure, retrying once", "account_id", acc.GetId(), "error", r.GetTransportError())
		r, bad = s.sendHubAccountRequest(ctx, acc, c, http.MethodPost, HubResetConsumePath, body)
	}
	if conflictOutcome := extractConsumeConflictOutcome(r); conflictOutcome != "" {
		return conflictOutcome, 0, nil, nil
	}
	if bad != nil {
		return "", 0, nil, bad
	}
	res := hubData(r.GetBody())
	outCode := cmp.Or(strings.TrimSpace(res.Get("outcome").Str), strings.TrimSpace(res.Get("code").Str))
	if rca := res.Get("reset_credits_available"); rca.Exists() && rca.Type == gjson.Number {
		n := int(rca.Int())
		availCount = &n
	}
	return outCode, int(res.Get("windows_reset").Int()), availCount, nil
}

func extractConsumeConflictOutcome(r *pluginv1.ExecutionHTTPResponse) string {
	if r == nil || r.GetStatus() != http.StatusConflict {
		return ""
	}
	code, _ := subhubclient.ExtractError(r.GetBody())
	if code == outcomeNothingToReset || code == outcomeNoCredit {
		return code
	}
	return ""
}

func (s *Service) restoreAccount(ctx context.Context, id int64) bool {
	out, err := pluginsdk.SetAccountAutomaticState(ctx, s.host(), &pluginv1.SetAccountAutomaticStateRequest{
		AccountId: id,
		State:     LiftUsageLimit(),
	})
	if err != nil {
		s.log().Warn("codex: clear the account state after a reset", "account_id", id, "error", err.Error())
		return false
	}
	return out.GetStatus() == "active"
}

func (s *Service) resetAccount(ctx context.Context, id int64) (*pluginv1.Account, Credentials, *pluginv1.HTTPResponse) {
	h := s.host()
	if h == nil {
		return nil, Credentials{}, errNotReady()
	}
	acc, err := h.Account(ctx, id)
	if status.Code(err) == codes.NotFound {
		return nil, Credentials{}, pluginsdk.ErrorResponse(http.StatusNotFound, "account_not_found", "no such ChatGPT (Codex) account / 找不到该 ChatGPT（Codex）账号")
	}
	if err != nil {
		return nil, Credentials{}, pluginsdk.Unavailable("read the account / 读取账号失败: " + err.Error())
	}
	c, err := ParseCredentials(acc.GetCredentialsJson())
	if err != nil || c.AccountAPIKey == "" {
		return nil, Credentials{}, pluginsdk.ErrorResponse(http.StatusConflict, "not_authorized", "the account has no usable account_api_key; authorize or bind a Codex Hub key first / 账号没有可用的 account_api_key，请先完成授权或绑定密钥")
	}
	return acc, c, nil
}

func (s *Service) sendHubAccountRequest(ctx context.Context, acc *pluginv1.Account, c Credentials, method, path string, body []byte) (*pluginv1.ExecutionHTTPResponse, *pluginv1.HTTPResponse) {
	hubBase, err := ResolveHubBaseURL(s.settings())
	if err != nil {
		return nil, flowError("hub_not_configured", status.Convert(err).Message())
	}
	id := acc.GetId()
	h := map[string]string{
		"authorization": "Bearer " + c.AccountAPIKey,
		"accept":        "application/json",
	}
	if body != nil {
		h["content-type"] = "application/json"
	}
	r, err := pluginsdk.SendAccountRequest(ctx, s.host(), &pluginv1.SendAccountRequestRequest{
		AccountId:  id,
		Method:     method,
		Url:        hubBase + path,
		Headers:    h,
		Body:       body,
		Background: false,
	})
	if err != nil {
		s.log().Warn("codex: send an account request", "account_id", id, "path", path, "error", err.Error())
		return nil, pluginsdk.Unavailable("the core could not send the request / 核心无法发送请求: " + err.Error())
	}
	return r, hubAccountFailure(r, c.AccountAPIKey)
}

func hubAccountFailure(r *pluginv1.ExecutionHTTPResponse, secrets ...string) *pluginv1.HTTPResponse {
	st := r.GetStatus()
	switch {
	case st == 0:
		return upstreamError("upstream_error", "cannot reach Codex Hub / 无法连接 Codex Hub: "+snippetText(r.GetTransportError(), secrets...))
	case st == http.StatusUnauthorized || st == http.StatusForbidden:
		return pluginsdk.ErrorResponse(http.StatusConflict, "auth_rejected", fmt.Sprintf("Codex Hub rejected the account API key (status %d); re-authorize or re-bind the account / Codex Hub 拒绝了账号密钥（状态 %d），请重新授权或绑定密钥", st, st))
	case st == http.StatusConflict:
		code, msg := subhubclient.ExtractError(r.GetBody())
		msg = cmp.Or(subhubclient.RedactSecrets(msg, secrets...), fmt.Sprintf("Codex Hub reported a conflict (status %d) / Codex Hub 返回冲突（状态 %d）", st, st))
		return pluginsdk.ErrorResponse(http.StatusConflict, cmp.Or(code, "conflict"), msg)
	case st < 200 || st > 299:
		return upstreamError("upstream_error", fmt.Sprintf("Codex Hub answered status %d / Codex Hub 返回状态 %d: %s", st, st, hubFailureText(r.GetBody(), secrets...)))
	}
	return nil
}

// ParseResetCredits leniently decodes a GET <hub>/api/v1/account/reset-credits JSON body,
// sorting credits soonest-expiry-first with open-ended credits last.
func ParseResetCredits(body []byte) (ResetCreditsResponse, error) {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return ResetCreditsResponse{}, errors.New("not a JSON object / 不是 JSON 对象")
	}
	res := hubData(body)
	out := ResetCreditsResponse{Credits: []ResetCredit{}}
	res.Get("credits").ForEach(func(_, c gjson.Result) bool {
		granted, _ := parseCreditUnix(c.Get("granted_at"))
		cr := ResetCredit{
			ID:          c.Get("id").String(),
			Title:       c.Get("title").String(),
			Description: c.Get("description").String(),
			Status:      c.Get("status").String(),
			GrantedAt:   granted,
		}
		if exp, ok := parseCreditUnix(c.Get("expires_at")); ok {
			cr.ExpiresAt = &exp
		}
		out.Credits = append(out.Credits, cr)
		return true
	})
	slices.SortStableFunc(out.Credits, compareCreditExpiry)
	if n := res.Get("available_count"); n.Exists() {
		out.AvailableCount = int(n.Int())
	} else {
		for _, c := range out.Credits {
			if c.Status == "available" {
				out.AvailableCount++
			}
		}
	}
	return out, nil
}

func parseCreditUnix(v gjson.Result) (int64, bool) {
	if v.Type == gjson.Number {
		n := v.Int()
		if n > 1e11 {
			n /= 1000
		}
		return n, n > 0
	}
	if v.Type == gjson.String {
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(v.Str)); err == nil {
			return t.Unix(), true
		}
	}
	return 0, false
}

func compareCreditExpiry(a, b ResetCredit) int {
	if a.ExpiresAt == nil || b.ExpiresAt == nil {
		if a.ExpiresAt == b.ExpiresAt {
			return 0
		}
		if a.ExpiresAt == nil {
			return 1
		}
		return -1
	}
	return cmp.Compare(*a.ExpiresAt, *b.ExpiresAt)
}
