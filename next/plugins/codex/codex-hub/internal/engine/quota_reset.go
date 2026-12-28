package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const resetConsumeLockTTL = 90 * time.Second

// QueryUsage queries GET {ChatGPTBase}/backend-api/wham/usage through the account's proxy
// (serving a 5s post-reset cached snapshot when fresh), with 1x 401 singleflight refresh retry.
func (e *Engine) QueryUsage(ctx context.Context, acc AccountRuntimeInfo) (*UsageQueryResult, error) {
	if e == nil || e.bridge == nil {
		return nil, errors.New("engine: bridge client is not started")
	}
	if acc.ID > 0 {
		if cached, ok := e.getCachedUsage(acc.ID); ok {
			return cached, nil
		}
	}
	return e.queryUsageUncached(ctx, acc, false)
}

func (e *Engine) queryUsageUncached(ctx context.Context, acc AccountRuntimeInfo, forceClearAutoLimit bool) (*UsageQueryResult, error) {
	effAcc, err := e.prepareAccountForExecution(ctx, acc)
	if err != nil {
		return nil, err
	}
	status, headers, body, transportErr, err := e.executeUsageCallWithRetry(ctx, &effAcc)
	if err != nil {
		return nil, err
	}

	protoAcc := effAcc.ToProtoAccount()
	outcome, err := e.acctSvc.ParseAndCacheQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{
		Account:        protoAcc,
		Status:         int32(status),
		Headers:        flattenHTTPHeaders(headers),
		Body:           body,
		TransportError: transportErr,
	})
	if err != nil {
		return nil, err
	}
	if outcome.ObservedPlanType != "" {
		e.sim.OnQuotaPlanObserved(ctx, protoAcc, effAcc.ResolvedCredentials(), outcome.ObservedPlanType)
	}

	out := buildUsageQueryResult(status, headers, body, outcome)
	if forceClearAutoLimit && out.ErrorType == "" {
		out.Recovered = true
	}
	if e.accounts != nil && effAcc.ID > 0 && out.ErrorType == "" {
		snap := usageResultToSnapshotUpdate(out, e.now())
		_ = e.accounts.UpdateQuotaSnapshot(ctx, effAcc.ID, snap)
		if e.quotaWriter != nil {
			e.quotaWriter.recordSyncSnapshot(effAcc.ID, snap)
		}
	}
	return out, nil
}

func (e *Engine) refreshQuotaByID(ctx context.Context, accountID int64) error {
	if e == nil || e.accounts == nil || accountID <= 0 {
		return nil
	}
	info, err := e.accounts.GetAccount(ctx, accountID)
	if err != nil {
		return err
	}
	res, err := e.QueryUsage(ctx, *info)
	if err != nil {
		return err
	}
	if res.ErrorType != "" {
		return errors.New(res.ErrorMessage)
	}
	return nil
}

func (e *Engine) executeUsageCallWithRetry(
	ctx context.Context,
	acc *AccountRuntimeInfo,
) (int, http.Header, []byte, string, error) {
	status, headers, body, transportErr, usedToken, err := e.doUsageHTTPOnce(ctx, *acc)
	if err != nil {
		return 0, nil, nil, "", err
	}
	if status == http.StatusUnauthorized && acc.ID > 0 {
		hasRefresh := acc.ResolvedCredentials().RefreshToken != ""
		refreshed, rErr := e.refreshRuntimeAccountOn401(ctx, acc, usedToken)
		if hasRefresh && IsTransientRefreshError(rErr) {
			return 0, nil, nil, "", rErr
		}
		if refreshed {
			status, headers, body, transportErr, _, err = e.doUsageHTTPOnce(ctx, *acc)
			if err != nil {
				return 0, nil, nil, "", err
			}
		}
	}
	return status, headers, body, transportErr, nil
}

func (e *Engine) doUsageHTTPOnce(
	ctx context.Context,
	acc AccountRuntimeInfo,
) (int, http.Header, []byte, string, string, error) {
	protoAcc := acc.ToProtoAccount()
	creds := acc.ResolvedCredentials()
	qReq, err := account.BuildQuotaRequest(
		ctx,
		&pluginv1.BuildQuotaRequestRequest{Account: protoAcc},
		e.ep.ChatGPT,
		e.Settings(),
		e.sim.AuxDecorator(),
	)
	if err != nil {
		return 0, nil, nil, "", creds.AccessToken, err
	}
	resp, doErr := e.bridge.DoHTTP(ctx, bridge.CallSpec{
		AccountID: acc.ID,
		ProxyURL:  acc.ProxyURL,
		Method:    qReq.GetMethod(),
		URL:       qReq.GetUrl(),
		Headers:   qReq.GetHeaders(),
	})
	if doErr != nil {
		return 0, nil, nil, RedactRuntimeSecrets(doErr.Error(), acc.ProxyURL, creds), creds.AccessToken, nil
	}
	defer resp.Body.Close()
	body, rErr := readBoundedBody(resp.Body, maxAuxResponseBodyBytes)
	if rErr != nil {
		return 0, nil, nil, RedactRuntimeSecrets(rErr.Error(), acc.ProxyURL, creds), creds.AccessToken, nil
	}
	e.sim.RecordAuxResponseCookies(ctx, protoAcc, qReq.GetUrl(), flattenHTTPHeaders(resp.Header))
	return resp.StatusCode, resp.Header, body, "", creds.AccessToken, nil
}

// ListResetCredits queries GET {ChatGPTBase}/backend-api/wham/rate-limit-reset-credits via bridge.
func (e *Engine) ListResetCredits(ctx context.Context, acc AccountRuntimeInfo) (*ResetCreditsListResult, error) {
	if e == nil || e.bridge == nil {
		return nil, errors.New("engine: bridge client is not started")
	}
	effAcc, err := e.prepareAccountForExecution(ctx, acc)
	if err != nil {
		return nil, err
	}
	status, body, err := e.doWhamJSONWithRetry(ctx, &effAcc, http.MethodGet, account.ResetCreditsPath, account.AuxKindResetList, nil, false)
	if err != nil {
		return nil, err
	}
	if err := checkWhamStatus(status, body, effAcc.ProxyURL, effAcc.ResolvedCredentials()); err != nil {
		return nil, err
	}
	parsed, err := account.ParseResetCredits(body)
	if err != nil {
		return nil, fmt.Errorf("parse reset credits response: %w", err)
	}
	if effAcc.ID > 0 {
		e.acctSvc.StoreResetCount(ctx, effAcc.ID, parsed.AvailableCount)
		if e.accounts != nil {
			now := e.now().UTC()
			cnt := parsed.AvailableCount
			snap := QuotaSnapshotUpdate{ObservedAt: now, ResetCreditsAvailable: &cnt, ResetCreditsUpdatedAt: &now}
			_ = e.accounts.UpdateQuotaSnapshot(ctx, effAcc.ID, snap)
			if e.quotaWriter != nil {
				e.quotaWriter.recordSyncSnapshot(effAcc.ID, snap)
			}
		}
	}
	var rawJSON json.RawMessage
	if gjson.ValidBytes(body) {
		rawJSON = json.RawMessage(bytes.Clone(body))
	}
	return &ResetCreditsListResult{
		AvailableCount: parsed.AvailableCount,
		Credits:        parsed.Credits,
		RawBody:        rawJSON,
	}, nil
}

// ConsumeResetCredit spends one official reset credit under a per-account lock,
// retrying once with the same redeem_request_id on transport failure, rotating local
// SessionSlots, refreshing usage once, and caching the fresh snapshot for 5 seconds.
func (e *Engine) ConsumeResetCredit(ctx context.Context, acc AccountRuntimeInfo, creditID string, redeemRequestID ...string) (*ResetCreditConsumeResult, error) {
	rawRedeem := ""
	if len(redeemRequestID) > 0 {
		rawRedeem = redeemRequestID[0]
	}
	return e.consumeResetCreditInternal(ctx, acc, creditID, rawRedeem, false)
}

func (e *Engine) executeAutoResetConsume(ctx context.Context, accountID int64, redeemRequestID string) (account.AutoResetConsumeResult, error) {
	if e == nil || e.accounts == nil || accountID <= 0 {
		return account.AutoResetConsumeResult{}, errors.New("engine: account backend not configured")
	}
	info, err := e.accounts.GetAccount(ctx, accountID)
	if err != nil {
		return account.AutoResetConsumeResult{}, err
	}
	res, err := e.consumeResetCreditInternal(ctx, *info, "", redeemRequestID, true)
	if err != nil {
		var fe *OAuthFlowError
		if errors.As(err, &fe) {
			switch fe.Code {
			case "busy":
				return account.AutoResetConsumeResult{Busy: true}, nil
			case "no_credit":
				return account.AutoResetConsumeResult{Outcome: account.OutcomeNoCredit}, nil
			case "nothing_to_reset":
				return account.AutoResetConsumeResult{Outcome: account.OutcomeNothingToReset}, nil
			}
		}
		return account.AutoResetConsumeResult{}, err
	}
	return account.AutoResetConsumeResult{Outcome: res.Outcome, WindowsReset: res.WindowsReset}, nil
}

func (e *Engine) consumeResetCreditInternal(
	ctx context.Context,
	acc AccountRuntimeInfo,
	creditID, rawRedeemID string,
	fromAutoReset bool,
) (*ResetCreditConsumeResult, error) {
	if e == nil || e.bridge == nil {
		return nil, errors.New("engine: bridge client is not started")
	}
	if acc.ID > 0 {
		unlock, ok, err := e.tryLock(ctx, account.ResetLockName(acc.ID), resetConsumeLockTTL)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &OAuthFlowError{
				StatusCode: http.StatusConflict,
				Code:       "busy",
				Message:    "a reset of this account is already running; wait for it / 该账号正在重置，请等待完成",
			}
		}
		defer unlock(context.WithoutCancel(ctx))
	}

	e.invalidateCachedUsage(acc.ID)
	effAcc, err := e.prepareAccountForExecution(ctx, acc)
	if err != nil {
		return nil, err
	}
	redeemID := codexprim.NewUUIDv4()
	if codexprim.IsValidUUID(rawRedeemID) {
		redeemID = strings.ToLower(strings.TrimSpace(rawRedeemID))
	}
	reqPayload := map[string]string{"redeem_request_id": redeemID}
	if cleanCredit := strings.TrimSpace(creditID); cleanCredit != "" {
		reqPayload["credit_id"] = cleanCredit
	}
	reqBytes, _ := json.Marshal(reqPayload)

	status, body, err := e.doWhamJSONWithRetry(ctx, &effAcc, http.MethodPost, account.ResetConsumePath, account.AuxKindResetConsume, reqBytes, true)
	if err != nil {
		return nil, err
	}
	if err := checkWhamStatus(status, body, effAcc.ProxyURL, effAcc.ResolvedCredentials()); err != nil {
		return nil, err
	}
	return e.finalizeResetConsume(ctx, effAcc, body, fromAutoReset)
}

func (e *Engine) finalizeResetConsume(ctx context.Context, acc AccountRuntimeInfo, body []byte, fromAutoReset bool) (*ResetCreditConsumeResult, error) {
	doc := gjson.ParseBytes(body)
	outcome := strings.TrimSpace(doc.Get("code").String())
	windows := int(doc.Get("windows_reset").Int())

	switch outcome {
	case "nothing_to_reset":
		return nil, &OAuthFlowError{StatusCode: http.StatusConflict, Code: "nothing_to_reset", Message: "no usage window can be reset right now; no reset was used / 当前没有可重置的用量窗口，未消耗重置次数"}
	case "no_credit":
		if acc.ID > 0 {
			e.acctSvc.StoreResetCount(ctx, acc.ID, 0)
			if e.accounts != nil {
				now, zero := e.now().UTC(), 0
				_ = e.accounts.UpdateQuotaSnapshot(ctx, acc.ID, QuotaSnapshotUpdate{ObservedAt: now, ResetCreditsAvailable: &zero, ResetCreditsUpdatedAt: &now})
			}
		}
		return nil, &OAuthFlowError{StatusCode: http.StatusConflict, Code: "no_credit", Message: "the account has no reset credit left / 该账号没有剩余的重置次数"}
	case "reset", "already_redeemed":
	default:
		return nil, &OAuthFlowError{StatusCode: http.StatusBadGateway, Code: "upstream_error", Message: "unknown reset outcome / 未知的重置结果: " + textutil.Clip(outcome, 64)}
	}

	if acc.ID > 0 {
		e.acctSvc.OnResetConsumed(ctx, acc.ID)
		if !fromAutoReset {
			e.acctSvc.ClearAutoResetState(ctx, acc.ID)
		}
	}

	out := &ResetCreditConsumeResult{Outcome: outcome, WindowsReset: windows}
	usageRes, uErr := e.queryUsageUncached(ctx, acc, true)
	if uErr != nil {
		out.UsageError = uErr.Error()
	} else if usageRes.ErrorType != "" {
		out.UsageError = usageRes.ErrorMessage
		out.Usage = usageRes
	} else {
		out.UsageRefreshed = true
		out.Usage = usageRes
		e.putCachedUsage(acc.ID, usageRes)
	}
	return out, nil
}
