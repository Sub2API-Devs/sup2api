package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	deviceSessionTTL    = 15 * time.Minute
	devicePollLock      = 50 * time.Second
	defaultPollInterval = 5
	maxPollInterval     = 60
	slowDownStep        = 5
	ssoTokenAttempts    = 10
)

// The states of a device authorization.
const (
	DevicePending = "pending"
	DeviceDone    = "done"
	DeviceExpired = "expired"
	DeviceError   = "error"
)

type deviceState struct {
	DeviceCode string         `json:"device_code"`
	Interval   int            `json:"interval"`
	ExpiresAt  int64          `json:"expires_at"`
	LastPollMs int64          `json:"last_poll_ms"`
	Options    AccountOptions `json:"options"`
}

// DeviceStart is a device authorization to finish with PollDevice.
type DeviceStart struct {
	SessionID               string `json:"session_id"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	VerificationURL         string `json:"verification_url"` // the best of the two to open
	Interval                int    `json:"interval"`
	ExpiresIn               int    `json:"expires_in"`
}

// DevicePoll is the state of a device authorization. Login is set once it is done.
type DevicePoll struct {
	Status   string
	Interval int
	Message  string
	Login    *store.UpsertResult
}

// deviceCode is the answer of the device endpoint.
type deviceCode struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	Interval                int    `json:"interval"`
	ExpiresIn               int    `json:"expires_in"`
}

func (e *Engine) requestDeviceCode(ctx context.Context, x exit, team bool) (deviceCode, error) {
	var code deviceCode
	status, body, err := e.authPost(ctx, x, "/oauth2/device/code", grok.DeviceHeaders(x.client), grok.DeviceCodeForm(team))
	if err != nil {
		return code, err
	}
	if status/100 != 2 {
		return code, flowError(http.StatusBadGateway, "device_start_failed", "xAI issued no device code / 申请设备码失败: "+grok.DescribeOAuthError(status, body))
	}
	if json.Unmarshal(body, &code) != nil || code.DeviceCode == "" || code.UserCode == "" {
		return code, flowError(http.StatusBadGateway, "invalid_device_response", "xAI's device code answer is incomplete / 设备码响应不完整")
	}
	return code, nil
}

// StartDevice starts a device authorization.
func (e *Engine) StartDevice(ctx context.Context, o AccountOptions, team bool) (*DeviceStart, error) {
	x, err := e.exitFor(ctx, o)
	if err != nil {
		return nil, err
	}
	code, err := e.requestDeviceCode(ctx, x, team)
	if err != nil {
		return nil, err
	}
	ttl := deviceSessionTTL
	if code.ExpiresIn > 0 {
		ttl = min(ttl, time.Duration(code.ExpiresIn)*time.Second)
	}
	interval := defaultPollInterval
	if code.Interval > 0 {
		interval = min(code.Interval, maxPollInterval)
	}
	id := oauthutil.RandomToken(24)
	state := deviceState{DeviceCode: code.DeviceCode, Interval: interval, ExpiresAt: e.cfg.Now().Add(ttl).Unix(), Options: o}
	if err := e.flows.Save(ctx, flowDevice, id, state, ttl); err != nil {
		return nil, err
	}
	return &DeviceStart{
		SessionID: id, UserCode: code.UserCode, VerificationURI: code.VerificationURI, VerificationURIComplete: code.VerificationURIComplete,
		VerificationURL: cmp.Or(code.VerificationURIComplete, code.VerificationURI), Interval: interval, ExpiresIn: int(ttl / time.Second),
	}, nil
}

// PollDevice asks once whether the owner approved the device. Calls that come too early, or while another one runs,
// are answered without asking xAI.
func (e *Engine) PollDevice(ctx context.Context, sessionID string, o AccountOptions) (*DevicePoll, error) {
	if sessionID == "" {
		return nil, flowError(http.StatusBadRequest, "missing_session_id", "session_id is required / 缺少 session_id")
	}
	unlock, ok, err := e.cfg.Valkey.TryLock(ctx, "grok_device:"+hubcore.ShortSHA256Hex(sessionID, 16), devicePollLock)
	if err != nil {
		return nil, err
	}
	if !ok {
		return &DevicePoll{Status: DevicePending, Interval: defaultPollInterval}, nil
	}
	defer unlock(context.WithoutCancel(ctx))

	expired := &DevicePoll{Status: DeviceExpired, Message: "The device code expired; start again / 设备码已过期，请重新开始"}
	var state deviceState
	var refused *FlowError
	if err := flowState(ctx, e.flows.Load, flowDevice, sessionID, &state); errors.As(err, &refused) && refused.Code == codeSessionExpired {
		return expired, nil
	} else if err != nil {
		return nil, err
	}
	now := e.cfg.Now()
	left := time.Unix(state.ExpiresAt, 0).Sub(now)
	if left <= 0 {
		e.dropFlow(ctx, flowDevice, sessionID)
		return expired, nil
	}
	pending := &DevicePoll{Status: DevicePending, Interval: state.Interval}
	// A second of tolerance: browser timers are not exact.
	if now.UnixMilli()-state.LastPollMs < int64(max(state.Interval-1, 1))*1000 {
		return pending, nil
	}
	state.LastPollMs = now.UnixMilli()
	if err := e.flows.Save(ctx, flowDevice, sessionID, state, left); err != nil {
		return nil, err
	}
	return e.askDevice(ctx, sessionID, state, left, o.over(state.Options))
}

func (e *Engine) askDevice(ctx context.Context, sessionID string, state deviceState, left time.Duration, o AccountOptions) (*DevicePoll, error) {
	x, err := e.exitFor(ctx, o)
	if err != nil {
		return nil, err
	}
	pending := &DevicePoll{Status: DevicePending, Interval: state.Interval}
	status, body, err := e.authPost(ctx, x, "/oauth2/token", grok.DeviceHeaders(x.client), grok.DeviceTokenForm(state.DeviceCode))
	var unreachable *hubcore.HubError
	if errors.As(err, &unreachable) {
		pending.Message = unreachable.Message
		return pending, nil
	}
	if err != nil {
		return nil, err
	}
	if status/100 == 2 {
		e.dropFlow(ctx, flowDevice, sessionID)
		login, err := e.finishLogin(ctx, body, grok.AuthTypeDevice, o)
		if err != nil {
			return nil, err
		}
		return &DevicePoll{Status: DeviceDone, Login: login}, nil
	}
	switch code := grok.OAuthErrorCode(body); {
	case code == "authorization_pending", status >= 500 && code == "":
		return pending, nil
	case code == "slow_down", status == http.StatusTooManyRequests:
		state.Interval = min(state.Interval+slowDownStep, maxPollInterval)
		pending.Interval = state.Interval
		return pending, e.flows.Save(ctx, flowDevice, sessionID, state, left)
	case code == "expired_token":
		e.dropFlow(ctx, flowDevice, sessionID)
		return &DevicePoll{Status: DeviceExpired, Message: "The device code expired; start again / 设备码已过期，请重新开始"}, nil
	}
	e.dropFlow(ctx, flowDevice, sessionID)
	return &DevicePoll{Status: DeviceError, Message: "The device was not authorized / 设备码授权失败: " + grok.DescribeOAuthError(status, body)}, nil
}

// ConvertSSO turns the cookie of a grok.com web login into the account's own CLI login: it starts a device
// authorization and approves it as the browser would. The cookie is used here only and never stored or logged. It is
// off unless the settings allow it: no official client logs in this way.
func (e *Engine) ConvertSSO(ctx context.Context, rawCookie string, o AccountOptions) (*store.UpsertResult, error) {
	if !e.Settings().webSSO() {
		return nil, flowError(http.StatusForbidden, "sso_disabled", "Web SSO conversion is disabled by default; use official OAuth PKCE or Device Code / Web SSO 网页转换默认已关闭，请使用官方 OAuth PKCE 或设备码授权")
	}
	cookie := grok.SSOCookie(rawCookie)
	if cookie == "" {
		return nil, flowError(http.StatusBadRequest, "missing_sso_token", "A grok.com SSO cookie is required / 请提供 Grok 网页登录的 SSO Cookie")
	}
	x, err := e.exitFor(ctx, o)
	if err != nil {
		return nil, err
	}
	if err := e.browserStep(ctx, x, http.MethodGet, e.cfg.Endpoints.Accounts+"/", cookie, nil); err != nil {
		return nil, err
	}
	// Asked for as the CLI, which has no web login: the cookie stays with the browser steps.
	code, err := e.requestDeviceCode(ctx, x, false)
	if err != nil {
		return nil, err
	}
	verify := url.Values{"user_code": {code.UserCode}}
	if err := e.browserStep(ctx, x, http.MethodPost, e.cfg.Endpoints.Auth+"/oauth2/device/verify", cookie, verify); err != nil {
		return nil, err
	}
	approve := url.Values{"user_code": {code.UserCode}, "action": {"allow"}, "principal_type": {"User"}, "principal_id": {""}}
	if err := e.browserStep(ctx, x, http.MethodPost, e.cfg.Endpoints.Auth+"/oauth2/device/approve", cookie, approve); err != nil {
		return nil, err
	}
	body, err := e.awaitDeviceToken(ctx, x, code.DeviceCode)
	if err != nil {
		return nil, err
	}
	return e.finishLogin(ctx, body, grok.AuthTypeSSO, o)
}

// browserStep makes one request of the web login. The first page may redirect within the site; a redirect to the
// sign-in page means the cookie is not valid.
func (e *Engine) browserStep(ctx context.Context, x exit, method, target, cookie string, form url.Values) error {
	resp, err := e.send(ctx, outbound{proxyURL: x.proxyURL, method: method, target: target,
		headers: grok.BrowserHeaders(cookie, form != nil), body: []byte(form.Encode())})
	if err != nil {
		return e.unreachable(ctx, x, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	location := strings.ToLower(resp.Header.Get("Location"))
	redirected := resp.StatusCode/100 == 3 && location != ""
	switch {
	case resp.StatusCode == http.StatusUnauthorized,
		redirected && (strings.Contains(location, "sign-in") || strings.Contains(location, "sign-up")):
		return flowError(http.StatusBadRequest, "sso_unauthorized", "The SSO cookie is invalid or expired / SSO Cookie 无效或已过期")
	case resp.StatusCode/100 == 2, redirected && method == http.MethodGet:
		return nil
	case hubcore.IsProxyChallenge403(resp.StatusCode, resp.Header, body):
		return hubcore.NewProxyHTML403Error("", 0)
	}
	return flowError(http.StatusBadGateway, "sso_failed", "xAI refused a step of the web login / xAI 网页登录步骤失败: "+grok.DescribeOAuthError(resp.StatusCode, body))
}

// awaitDeviceToken redeems a device code that was just approved; the approval may take a moment to arrive.
func (e *Engine) awaitDeviceToken(ctx context.Context, x exit, deviceCode string) ([]byte, error) {
	for attempt := 1; ; attempt++ {
		status, body, err := e.authPost(ctx, x, "/oauth2/token", grok.DeviceHeaders(x.client), grok.DeviceTokenForm(deviceCode))
		if err != nil {
			return nil, err
		}
		if status/100 == 2 {
			return body, nil
		}
		code := grok.OAuthErrorCode(body)
		if attempt == ssoTokenAttempts || (code != "authorization_pending" && code != "slow_down") {
			return nil, tokenRefused(status, body)
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(e.cfg.SSOPollGap):
		}
	}
}
