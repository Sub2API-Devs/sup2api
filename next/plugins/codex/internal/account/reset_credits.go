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
)

const (
	// ResetCreditsPath and ResetConsumePath are the ChatGPT wham reset-credit endpoints.
	ResetCreditsPath = "/backend-api/wham/rate-limit-reset-credits"
	ResetConsumePath = ResetCreditsPath + "/consume"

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

// HandleResetList fetches and caches an account's official rate-limit reset credits.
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
	r, bad := s.sendBackend(ctx, acc, c, http.MethodGet, ResetCreditsPath, nil)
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

// HandleResetConsume spends one reset credit under a per-account cluster lock.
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
	defer s.releaseLock(ctx, lock)

	outcome, windows, bad := s.consumeReset(ctx, acc, c, strings.TrimSpace(in.CreditID))
	if bad != nil {
		return bad, nil
	}
	switch outcome {
	case outcomeNothingToReset:
		return pluginsdk.ErrorResponse(http.StatusConflict, outcomeNothingToReset, "No usage window can be reset right now; no reset was used / 当前没有可重置的用量窗口，未消耗次数"), nil
	case outcomeNoCredit:
		return pluginsdk.ErrorResponse(http.StatusConflict, outcomeNoCredit, "The account has no reset left / 账号没有剩余重置次数"), nil
	}
	s.DeleteResetCount(ctx, id)
	if outcome != outcomeReset && outcome != outcomeAlreadyRedeemed {
		return upstreamError("upstream_error", "unknown reset outcome / 未知的重置结果: "+strconv.Quote(textutil.Clip(outcome, 64))), nil
	}
	s.onResetConsumed(ctx, id)
	out := ResetConsumeResponse{Outcome: outcome, WindowsReset: windows}
	out.UsageError = s.RefreshUsage(ctx, id)
	out.UsageRefreshed = out.UsageError == ""
	if out.UsageRefreshed {
		out.AccountRestored = s.activeAfterReset(ctx, id)
	} else {
		out.AccountRestored = s.restoreAccount(ctx, id)
	}
	s.deleteAutoResetRecord(ctx, id)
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

func sleepWithCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (s *Service) accountActive(ctx context.Context, id int64) bool {
	a, err := s.host().Account(ctx, id)
	if err != nil {
		s.log().Warn("codex: read the account after a reset", "account_id", id, "error", err.Error())
		return false
	}
	return a.GetProperties().GetStatus() == "active"
}

func (s *Service) consumeReset(ctx context.Context, acc *pluginv1.Account, c Credentials, creditID string) (outcome string, windows int, bad *pluginv1.HTTPResponse) {
	return s.consumeResetWithID(ctx, acc, c, creditID, codexprim.NewUUIDv4())
}

func (s *Service) consumeResetWithID(ctx context.Context, acc *pluginv1.Account, c Credentials, creditID, redeemReqID string) (outcome string, windows int, bad *pluginv1.HTTPResponse) {
	if redeemReqID == "" {
		redeemReqID = codexprim.NewUUIDv4()
	}
	body, _ := json.Marshal(consumeBody{RedeemRequestID: redeemReqID, CreditID: creditID})
	r, bad := s.sendBackend(ctx, acc, c, http.MethodPost, ResetConsumePath, body)
	if r != nil && r.GetStatus() == 0 {
		s.log().Warn("codex: reset consume transport failure, retrying once", "account_id", acc.GetId(), "error", r.GetTransportError())
		r, bad = s.sendBackend(ctx, acc, c, http.MethodPost, ResetConsumePath, body)
	}
	if bad != nil {
		return "", 0, bad
	}
	res := gjson.ParseBytes(r.GetBody())
	return res.Get("code").String(), int(res.Get("windows_reset").Int()), nil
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
	if err != nil || c.AccessToken == "" {
		return nil, Credentials{}, pluginsdk.ErrorResponse(http.StatusConflict, "not_authorized", "the account has no usable access_token; authorize it again / 账号没有可用的 access_token，请重新授权")
	}
	return acc, c, nil
}

func (s *Service) sendBackend(ctx context.Context, acc *pluginv1.Account, c Credentials, method, path string, body []byte) (*pluginv1.ExecutionHTTPResponse, *pluginv1.HTTPResponse) {
	id := acc.GetId()
	urlStr := s.ep.ChatGPT + path
	h := BackendHeaders(c, s.settings())
	if body != nil {
		h["content-type"] = "application/json"
	}
	auxKind := AuxKindResetList
	if path == ResetConsumePath {
		auxKind = AuxKindResetConsume
	}
	if s.decorateAux != nil {
		s.decorateAux(ctx, acc, auxKind, urlStr, h)
	}
	r, err := pluginsdk.SendAccountRequest(ctx, s.host(), &pluginv1.SendAccountRequestRequest{
		AccountId:  id,
		Method:     method,
		Url:        urlStr,
		Headers:    h,
		Body:       body,
		Background: false,
	})
	if err != nil {
		s.log().Warn("codex: send an account request", "account_id", id, "path", path, "error", err.Error())
		return nil, pluginsdk.Unavailable("the core could not send the request / 核心无法发送请求: " + err.Error())
	}
	if r != nil && r.GetStatus() > 0 {
		s.recordAuxResponseCookies(ctx, acc, urlStr, r.GetHeaders())
	}
	return r, backendFailure(r, c.AccessToken, c.RefreshToken, c.IDToken)
}

func backendFailure(r *pluginv1.ExecutionHTTPResponse, secrets ...string) *pluginv1.HTTPResponse {
	st := r.GetStatus()
	switch {
	case st == 0:
		return upstreamError("upstream_error", "cannot reach ChatGPT / 无法连接 ChatGPT: "+snippetText(r.GetTransportError(), secrets...))
	case st == http.StatusUnauthorized || st == http.StatusForbidden:
		return pluginsdk.ErrorResponse(http.StatusConflict, "auth_rejected", fmt.Sprintf("ChatGPT rejected the account's token (status %d); authorize the account again / ChatGPT 拒绝了账号令牌（状态 %d），请重新授权", st, st))
	case st < 200 || st > 299:
		return upstreamError("upstream_error", fmt.Sprintf("ChatGPT answered status %d / ChatGPT 返回状态 %d: %s", st, st, snippetText(string(r.GetBody()), secrets...)))
	}
	return nil
}

// ParseResetCredits leniently decodes a GET /wham/rate-limit-reset-credits JSON body,
// sorting credits soonest-expiry-first with open-ended credits last.
func ParseResetCredits(body []byte) (ResetCreditsResponse, error) {
	if !gjson.ValidBytes(body) {
		return ResetCreditsResponse{}, errors.New("not JSON / 不是 JSON")
	}
	res := gjson.ParseBytes(body)
	out := ResetCreditsResponse{Credits: []ResetCredit{}}
	res.Get("credits").ForEach(func(_, c gjson.Result) bool {
		granted, _ := parseRFC3339Unix(c.Get("granted_at").String())
		cr := ResetCredit{
			ID:          c.Get("id").String(),
			Title:       c.Get("title").String(),
			Description: c.Get("description").String(),
			Status:      c.Get("status").String(),
			GrantedAt:   granted,
		}
		if exp, ok := parseRFC3339Unix(c.Get("expires_at").String()); ok {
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

func compareCreditExpiry(a, b ResetCredit) int {
	switch {
	case a.ExpiresAt == nil && b.ExpiresAt == nil:
		return 0
	case a.ExpiresAt == nil:
		return 1
	case b.ExpiresAt == nil:
		return -1
	}
	return cmp.Compare(*a.ExpiresAt, *b.ExpiresAt)
}

func parseRFC3339Unix(s string) (int64, bool) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}
