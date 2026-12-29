package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
)

// ExecuteResponsesHTTP shapes an HTTP /v1/responses request via Simulator.SimulateUpstream,
// dispatches it through bridge with automatic 1x 401 singleflight refresh retry,
// and observes x-codex-* rate-limit headers (triggering auto_reset when 7d >= 100%).
func (e *Engine) ExecuteResponsesHTTP(
	ctx context.Context,
	acc AccountRuntimeInfo,
	meta RelayMeta,
	inboundHeaders map[string]string,
	rawBody []byte,
) (*UpstreamHTTPResult, error) {
	if e == nil || e.bridge == nil {
		return nil, errors.New("engine: bridge client is not started")
	}
	cleanHeaders, effMeta := extractAndStripHubHeaders(inboundHeaders, meta)
	effAcc, err := e.prepareAccountForExecution(ctx, acc)
	if err != nil {
		return nil, err
	}
	targetURL := e.responsesURL()

	upReq, usedCreds, err := e.shapeResponsesRequest(ctx, effAcc, effMeta, cleanHeaders, rawBody, wsShapeOpts{})
	if err != nil {
		return nil, err
	}
	resp, err := e.sendShapedHTTP(ctx, effAcc, upReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && effAcc.ID > 0 {
		resp, upReq, err = e.retryResponsesHTTPOn401(ctx, &effAcc, effMeta, cleanHeaders, rawBody, usedCreds.AccessToken, resp, upReq)
		if err != nil {
			return nil, err
		}
	}
	e.observeHTTPResponse(ctx, effAcc, targetURL, resp.StatusCode, resp.Header, !isProbeExecution(effMeta))
	return &UpstreamHTTPResult{
		StatusCode:    resp.StatusCode,
		Proto:         resp.Proto,
		Headers:       resp.Header,
		Body:          resp.Body,
		UpstreamModel: upReq.GetUpstreamModel(),
	}, nil
}

func (e *Engine) retryResponsesHTTPOn401(
	ctx context.Context,
	effAcc *AccountRuntimeInfo,
	effMeta RelayMeta,
	cleanHeaders map[string]string,
	rawBody []byte,
	usedToken string,
	firstResp *http.Response,
	firstReq *pluginv1.UpstreamRequest,
) (*http.Response, *pluginv1.UpstreamRequest, error) {
	refreshed, rErr := e.shouldRetryAfter401Refresh(ctx, effAcc, usedToken)
	if rErr != nil {
		_ = firstResp.Body.Close()
		return nil, nil, rErr
	}
	if !refreshed {
		return firstResp, firstReq, nil
	}
	_ = firstResp.Body.Close()
	upReq, _, err := e.shapeResponsesRequest(ctx, *effAcc, effMeta, cleanHeaders, rawBody, wsShapeOpts{})
	if err != nil {
		return nil, nil, err
	}
	resp, err := e.sendShapedHTTP(ctx, *effAcc, upReq)
	return resp, upReq, err
}

// ExecuteImagesHTTP shapes a POST /v1/images/{generations,edits} request into native
// /backend-api/codex/images/{generations,edits} wire format (including stream: true SSE
// wrapping) and dispatches it through bridge with 1x 401 singleflight refresh retry.
func (e *Engine) ExecuteImagesHTTP(
	ctx context.Context,
	acc AccountRuntimeInfo,
	meta RelayMeta,
	endpointPath string,
	inboundHeaders map[string]string,
	rawBody []byte,
) (*UpstreamHTTPResult, error) {
	if e == nil || e.bridge == nil {
		return nil, errors.New("engine: bridge client is not started")
	}
	cleanHeaders, effMeta := extractAndStripHubHeaders(inboundHeaders, meta)
	isEdit := isImagesEditPath(endpointPath, effMeta.Endpoint)
	wantStream := effMeta.Stream || gjson.GetBytes(rawBody, "stream").Bool()
	effMeta.Stream = wantStream
	effMeta.ClientProtocol = ProtocolImages
	if isEdit {
		effMeta.Endpoint = platforms.EndpointImagesEdits
	} else {
		effMeta.Endpoint = "images_generations"
	}

	effAcc, err := e.prepareAccountForExecution(ctx, acc)
	if err != nil {
		return nil, err
	}
	targetURL := e.sim.ImagesURL(isEdit)

	upReq, usedCreds, err := e.shapeImagesRequest(ctx, effAcc, effMeta, cleanHeaders, rawBody)
	if err != nil {
		return nil, err
	}
	resp, err := e.sendImagesHTTP(ctx, effAcc, upReq, isEdit, wantStream)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && effAcc.ID > 0 {
		resp, upReq, err = e.retryImagesHTTPOn401(ctx, &effAcc, effMeta, cleanHeaders, rawBody, isEdit, wantStream, usedCreds.AccessToken, resp, upReq)
		if err != nil {
			return nil, err
		}
	}
	e.observeHTTPResponse(ctx, effAcc, targetURL, resp.StatusCode, resp.Header, !isProbeExecution(effMeta))
	return &UpstreamHTTPResult{
		StatusCode:    resp.StatusCode,
		Proto:         resp.Proto,
		Headers:       resp.Header,
		Body:          resp.Body,
		UpstreamModel: upReq.GetUpstreamModel(),
	}, nil
}

func (e *Engine) retryImagesHTTPOn401(
	ctx context.Context,
	effAcc *AccountRuntimeInfo,
	effMeta RelayMeta,
	cleanHeaders map[string]string,
	rawBody []byte,
	isEdit, wantStream bool,
	usedToken string,
	firstResp *http.Response,
	firstReq *pluginv1.UpstreamRequest,
) (*http.Response, *pluginv1.UpstreamRequest, error) {
	refreshed, rErr := e.shouldRetryAfter401Refresh(ctx, effAcc, usedToken)
	if rErr != nil {
		_ = firstResp.Body.Close()
		return nil, nil, rErr
	}
	if !refreshed {
		return firstResp, firstReq, nil
	}
	_ = firstResp.Body.Close()
	upReq, _, err := e.shapeImagesRequest(ctx, *effAcc, effMeta, cleanHeaders, rawBody)
	if err != nil {
		return nil, nil, err
	}
	resp, err := e.sendImagesHTTP(ctx, *effAcc, upReq, isEdit, wantStream)
	return resp, upReq, err
}

// OpenResponsesWS shapes the initial Responses WebSocket handshake (and optional initialBody)
// via Simulator.SimulateUpstream(WebSocket: true) and dials upstream via bridge with 1x 401 refresh retry.
// On non-101 upstream refusal (e.g. 426, 401, 429), it returns (nil, refusalResult, nil).
func (e *Engine) OpenResponsesWS(
	ctx context.Context,
	acc AccountRuntimeInfo,
	meta RelayMeta,
	inboundHeaders map[string]string,
	initialBody []byte,
) (*UpstreamWSSession, *UpstreamHTTPResult, error) {
	if e == nil || e.bridge == nil {
		return nil, nil, errors.New("engine: bridge client is not started")
	}
	cleanHeaders, effMeta := extractAndStripHubHeaders(inboundHeaders, meta)
	effAcc, err := e.prepareAccountForExecution(ctx, acc)
	if err != nil {
		return nil, nil, err
	}
	hasInitial := len(bytes.TrimSpace(initialBody)) > 0
	seedBody := initialBody
	if !hasInitial {
		seedBody = synthesizeWSHandshakeSeed(cleanHeaders)
	}

	var hsLin WSHandshakeLineage
	upReq, usedCreds, err := e.shapeResponsesRequest(ctx, effAcc, effMeta, cleanHeaders, seedBody, wsShapeOpts{
		ws:           true,
		outHandshake: &hsLin,
	})
	if err != nil {
		return nil, nil, err
	}
	conn, hdrs, st, refusalBody, err := e.dialShapedWS(ctx, effAcc, upReq)
	if err != nil {
		e.cleanupFailedWSAttempt(ctx, effAcc.ID, upReq, hsLin, true)
		return nil, nil, err
	}
	if st != http.StatusSwitchingProtocols {
		e.cleanupFailedWSAttempt(ctx, effAcc.ID, upReq, hsLin, !e.bridge.BridgeActive())
	}
	if st == http.StatusUnauthorized && effAcc.ID > 0 {
		conn, hdrs, st, refusalBody, upReq, err = e.retryOpenWSOn401(
			ctx, &effAcc, effMeta, cleanHeaders, seedBody, &hsLin, usedCreds.AccessToken, hdrs, st, refusalBody, upReq,
		)
		if err != nil {
			return nil, nil, err
		}
	}
	e.observeHTTPResponse(ctx, effAcc, e.responsesURL(), st, hdrs, !isProbeExecution(effMeta))
	if st != http.StatusSwitchingProtocols {
		return nil, &UpstreamHTTPResult{
			StatusCode:    st,
			Proto:         "HTTP/1.1",
			Headers:       hdrs,
			Body:          io.NopCloser(bytes.NewReader(refusalBody)),
			BodyBytes:     refusalBody,
			UpstreamModel: upReq.GetUpstreamModel(),
		}, nil
	}

	hsTurnState := strings.TrimSpace(hdrs.Get("X-Codex-Turn-State"))
	return &UpstreamWSSession{
		Conn:               conn,
		HandshakeHeaders:   hdrs,
		HandshakeTurnState: hsTurnState,
		HandshakeLineage:   &hsLin,
		ShapedInitialFrame: finalizeShapedInitialWSFrame(hasInitial, upReq.GetBody(), e.bridge.BridgeActive(), hsTurnState),
		UpstreamModel:      upReq.GetUpstreamModel(),
		engine:             e,
		accountID:          effAcc.ID,
	}, nil, nil
}

// ShapeWSTurnFrame shapes a client response.create WebSocket JSON frame via Simulator.SimulateUpstream(WebSocket: true, WSFrameOnly: true).
func (e *Engine) ShapeWSTurnFrame(
	ctx context.Context,
	acc AccountRuntimeInfo,
	meta RelayMeta,
	inboundHeaders map[string]string,
	frameJSON []byte,
) ([]byte, error) {
	return e.ShapeWSTurnFrameWithLineage(ctx, acc, meta, inboundHeaders, frameJSON, nil, false)
}

// ShapeWSTurnFrameWithLineage shapes a client response.create WebSocket JSON frame on an
// already-open connection without re-reserving WS connection budgets.
func (e *Engine) ShapeWSTurnFrameWithLineage(
	ctx context.Context,
	acc AccountRuntimeInfo,
	meta RelayMeta,
	inboundHeaders map[string]string,
	frameJSON []byte,
	handshake *WSHandshakeLineage,
	matchHandshakeTurn1 bool,
) ([]byte, error) {
	if e == nil {
		return nil, errors.New("engine: nil engine")
	}
	cleanHeaders, effMeta := extractAndStripHubHeaders(inboundHeaders, meta)
	effAcc, err := e.prepareAccountForExecution(ctx, acc)
	if err != nil {
		return nil, err
	}
	upReq, _, err := e.shapeResponsesRequest(ctx, effAcc, effMeta, cleanHeaders, frameJSON, wsShapeOpts{
		ws:          true,
		wsFrameOnly: true,
		replaceTurn: matchHandshakeTurn1 && handshake != nil && !handshake.IsPrewarm,
		restored:    resolveWSFrameLineageOverride(handshake, matchHandshakeTurn1),
	})
	if err != nil {
		return nil, err
	}
	bridgeActive := e.bridge != nil && e.bridge.BridgeActive()
	return stripWSObsMetaIfDirect(upReq.GetBody(), bridgeActive), nil
}

// ClassifyUpstreamFailure classifies a non-2xx upstream HTTP/WebSocket response using
// account-aware Codex quota headers, Credits shields, and auto-reset anti-disable logic.
func (e *Engine) ClassifyUpstreamFailure(
	ctx context.Context,
	acc AccountRuntimeInfo,
	statusCode int,
	headers http.Header,
	bodyPrefix []byte,
) *pluginv1.ClassifyErrorResponse {
	if e == nil || e.acctSvc == nil {
		return nil
	}
	if acc.ID > 0 {
		e.acctSvc.UpsertAccountSettingsJSON(acc.ID, acc.SettingsJSON())
	}
	resp, err := e.acctSvc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account:    acc.ToProtoAccount(),
		Status:     int32(statusCode),
		Headers:    flattenHTTPHeaders(headers),
		BodyPrefix: bodyPrefix,
	}, defaultCodexQuotaHeaders)
	if err != nil {
		return nil
	}
	return resp
}

func (e *Engine) prepareAccountForExecution(ctx context.Context, acc AccountRuntimeInfo) (AccountRuntimeInfo, error) {
	if acc.ID > 0 {
		e.acctSvc.UpsertAccountSettingsJSON(acc.ID, acc.SettingsJSON())
	}
	creds := acc.ResolvedCredentials()
	if e.isAuthExpiredWithDeadToken(acc.Status, creds) {
		return AccountRuntimeInfo{}, newDeadTokenAuthRejectedError(acc.ID)
	}
	if e.shouldEnsureTokenBeforeExec(acc.ID, creds) {
		fresh, err := e.EnsureValidToken(ctx, acc.ID)
		if err != nil && (IsAuthRejected(err) || creds.AccessToken == "") {
			return AccountRuntimeInfo{}, err
		}
		if err == nil && fresh != nil && fresh.AccessToken != "" {
			creds = *fresh
		}
	}
	acc.Credentials = creds
	acc.SubscriptionActiveUntil = creds.SubscriptionActiveUntil
	return acc, nil
}

func (e *Engine) isAuthExpiredWithDeadToken(status string, creds AccountCredentials) bool {
	if !strings.EqualFold(strings.TrimSpace(status), "auth_expired") {
		return false
	}
	if creds.AccessToken == "" {
		return true
	}
	exp := effectiveTokenExpiry(creds)
	return exp > 0 && exp <= e.now().Add(e.ensureWindow).Unix()
}

func newDeadTokenAuthRejectedError(accountID int64) *RefreshError {
	return &RefreshError{
		Kind:      RefreshFailureAuthRejected,
		AccountID: accountID,
		Message:   "account OAuth token is expired or revoked; re-authorization required / 账号 OAuth 令牌已过期或被撤销，需要重新授权",
	}
}

func (e *Engine) shouldEnsureTokenBeforeExec(accountID int64, creds AccountCredentials) bool {
	if accountID <= 0 || e.accounts == nil {
		return false
	}
	if creds.AccessToken == "" {
		return true
	}
	exp := effectiveTokenExpiry(creds)
	return exp > 0 && exp <= e.now().Add(e.ensureWindow).Unix() && creds.RefreshToken != ""
}
