package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func buildUsageQueryResult(status int, headers http.Header, body []byte, outcome account.QuotaOutcome) *UsageQueryResult {
	out := &UsageQueryResult{
		StatusCode:            status,
		Headers:               headers,
		PlanType:              outcome.ObservedPlanType,
		ResetCreditsAvailable: outcome.ResetCreditsCount,
		Credits:               outcome.Credits,
		ProxyHTML403:          hubcore.IsProxyChallenge403(status, headers, body),
	}
	if len(body) > 0 && gjson.ValidBytes(body) {
		out.RawBody = json.RawMessage(bytes.Clone(body))
	}
	qRes := outcome.Result
	switch qRes.GetErrorType() {
	case pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED:
		out.ErrorType = string(RefreshFailureAuthRejected)
		out.ErrorMessage = qRes.GetErrorMessage()
		return out
	case pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT:
		out.ErrorType = string(RefreshFailureTransient)
		out.ErrorMessage = qRes.GetErrorMessage()
		return out
	}
	out.Recovered = qRes.GetAutomaticState().GetAction() == pluginv1.AccountAutomaticState_ACTION_CLEAR
	for _, w := range qRes.GetWindows() {
		snap := UsageWindowSnapshot{
			Key:                w.GetKey(),
			Utilization:        w.GetUtilization(),
			UtilizationUnknown: w.GetUtilizationUnknown(),
			ResetsAtUnix:       w.GetResetsAtUnix(),
		}
		out.Windows = append(out.Windows, snap)
		applyWindowToUsageResult(out, snap)
	}
	return out
}

func applyWindowToUsageResult(dst *UsageQueryResult, w UsageWindowSnapshot) {
	switch w.Key {
	case "5h":
		if !w.UtilizationUnknown {
			v := w.Utilization
			dst.Quota5hPercent = &v
		}
		if w.ResetsAtUnix > 0 {
			r := w.ResetsAtUnix
			dst.Quota5hResetAt = &r
		}
	case "7d":
		if !w.UtilizationUnknown {
			v := w.Utilization
			dst.Quota7dPercent = &v
		}
		if w.ResetsAtUnix > 0 {
			r := w.ResetsAtUnix
			dst.Quota7dResetAt = &r
		}
	}
}

func usageResultToSnapshotUpdate(res *UsageQueryResult, now time.Time) QuotaSnapshotUpdate {
	up := QuotaSnapshotUpdate{
		ObservedAt:           now,
		PlanType:             res.PlanType,
		Quota5hPercent:       res.Quota5hPercent,
		Quota7dPercent:       res.Quota7dPercent,
		ClearAutoLimitReason: res.Recovered,
	}
	if res.PlanType != "" {
		t := now.UTC()
		up.PlanVerifiedAt = &t
	}
	if res.Quota5hResetAt != nil && *res.Quota5hResetAt > 0 {
		t := time.Unix(*res.Quota5hResetAt, 0).UTC()
		up.Quota5hResetAt = &t
	}
	if res.Quota7dResetAt != nil && *res.Quota7dResetAt > 0 {
		t := time.Unix(*res.Quota7dResetAt, 0).UTC()
		up.Quota7dResetAt = &t
	}
	if res.ResetCreditsAvailable != nil {
		cnt := *res.ResetCreditsAvailable
		t := now.UTC()
		up.ResetCreditsAvailable = &cnt
		up.ResetCreditsUpdatedAt = &t
	}
	if res.Credits != nil {
		hc := res.Credits.HasCredits
		ul := res.Credits.Unlimited
		bal := res.Credits.Balance
		up.CreditsHasCredits = &hc
		up.CreditsUnlimited = &ul
		up.CreditsBalance = &bal
	}
	return up
}

// whamAnswer is an answer of a wham endpoint.
type whamAnswer struct {
	status  int
	headers http.Header
	body    []byte
}

func (e *Engine) doWhamJSONWithRetry(
	ctx context.Context,
	acc *AccountRuntimeInfo,
	method, path, auxKind string,
	body []byte,
	retryTransportOnce bool,
) (whamAnswer, error) {
	usedTok := acc.ResolvedCredentials().AccessToken
	answer, err := e.doWhamOnce(ctx, *acc, method, path, auxKind, body)
	if err != nil && retryTransportOnce {
		answer, err = e.doWhamOnce(ctx, *acc, method, path, auxKind, body)
	}
	if err != nil {
		return whamAnswer{}, whamUnreachable(err, acc)
	}
	if answer.status != http.StatusUnauthorized || acc.ID <= 0 {
		return answer, nil
	}
	hasRefresh := acc.ResolvedCredentials().RefreshToken != ""
	refreshed, rErr := e.refreshRuntimeAccountOn401(ctx, acc, usedTok)
	if hasRefresh && IsTransientRefreshError(rErr) {
		return whamAnswer{}, rErr
	}
	if !refreshed {
		return answer, nil
	}
	if answer, err = e.doWhamOnce(ctx, *acc, method, path, auxKind, body); err != nil {
		return whamAnswer{}, whamUnreachable(err, acc)
	}
	return answer, nil
}

func whamUnreachable(err error, acc *AccountRuntimeInfo) error {
	return &OAuthFlowError{
		StatusCode: http.StatusBadGateway, Code: "upstream_error",
		Message: "cannot reach ChatGPT / 无法连接 ChatGPT: " + RedactRuntimeSecrets(err.Error(), acc.ProxyURL, acc.ResolvedCredentials()),
	}
}

func (e *Engine) doWhamOnce(ctx context.Context, acc AccountRuntimeInfo, method, path, auxKind string, body []byte) (whamAnswer, error) {
	protoAcc := acc.ToProtoAccount()
	targetURL := e.ep.ChatGPT + path
	headers := account.BackendHeaders(acc.ResolvedCredentials(), e.Settings())
	if body != nil {
		headers["content-type"] = "application/json"
	}
	e.sim.DecorateAux(ctx, protoAcc, auxKind, targetURL, headers)

	resp, err := e.bridge.DoHTTP(ctx, bridge.CallSpec{
		AccountID: acc.ID,
		ProxyURL:  acc.ProxyURL,
		Method:    method,
		URL:       targetURL,
		Headers:   headers,
		Body:      body,
	})
	if err != nil {
		return whamAnswer{}, err
	}
	defer resp.Body.Close()
	respBody, err := readBoundedBody(resp.Body, maxAuxResponseBodyBytes)
	if err != nil {
		return whamAnswer{}, err
	}
	e.sim.RecordAuxResponseCookies(ctx, protoAcc, targetURL, flattenHTTPHeaders(resp.Header))
	return whamAnswer{status: resp.StatusCode, headers: resp.Header, body: respBody}, nil
}

func checkWhamStatus(answer whamAnswer, proxyURL string, creds AccountCredentials) error {
	status := answer.status
	if status >= 200 && status <= 299 {
		return nil
	}
	if hubcore.IsProxyChallenge403(status, answer.headers, answer.body) {
		return &OAuthFlowError{StatusCode: http.StatusBadGateway, Code: hubcore.CodeProxyError, Message: hubcore.NewProxyHTML403Error("", 0).Message}
	}
	redacted := textutil.Clip(strings.TrimSpace(RedactRuntimeSecrets(string(answer.body), proxyURL, creds)), 200)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return &OAuthFlowError{
			StatusCode: http.StatusConflict,
			Code:       "auth_rejected",
			Message:    fmt.Sprintf("ChatGPT rejected the account token (status %d); authorize the account again / ChatGPT 拒绝了账号令牌（状态码 %d），请重新授权该账号", status, status),
		}
	}
	return &OAuthFlowError{
		StatusCode: http.StatusBadGateway,
		Code:       "upstream_error",
		Message:    fmt.Sprintf("ChatGPT returned an error / ChatGPT 返回错误: status %d: %s", status, redacted),
	}
}
