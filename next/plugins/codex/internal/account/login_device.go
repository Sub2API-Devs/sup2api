package account

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	defaultDevicePollInterval = 5
	maxDevicePollInterval     = 60
	deviceSlowDownStep        = 5
	devicePollLockTTL         = 50 * time.Second

	pollStatusPending = "pending"
	pollStatusDone    = "done"
	pollStatusExpired = "expired"
	pollStatusError   = "error"
)

type deviceSession struct {
	DeviceAuthID string `json:"device_auth_id"`
	UserCode     string `json:"user_code"`
	Interval     int    `json:"interval"`
	ExpiresAt    int64  `json:"expires_at"`
	LastPollMs   int64  `json:"last_poll_ms,omitempty"`
}

// DeviceStartResponse answers POST /auth/device/start.
type DeviceStartResponse struct {
	SessionID       string `json:"session_id"`
	VerificationURL string `json:"verification_url"`
	UserCode        string `json:"user_code"`
	Interval        int    `json:"interval"`
	ExpiresIn       int    `json:"expires_in"`
}

// DevicePollResponse answers POST /auth/device/poll.
type DevicePollResponse struct {
	Status      string       `json:"status"`
	Credentials *Credentials `json:"credentials,omitempty"`
	Message     string       `json:"message,omitempty"`
	Interval    int          `json:"interval,omitempty"`
}

type sessionRequest struct {
	SessionID string `json:"session_id"`
}

// PollLockName returns the hashed cluster lock name for a device-code session.
func PollLockName(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return "device_poll:" + hex.EncodeToString(sum[:16])
}

func parseDeviceInterval(r gjson.Result) int {
	n := 0
	switch r.Type {
	case gjson.Number:
		n = int(r.Int())
	case gjson.String:
		n, _ = strconv.Atoi(strings.TrimSpace(r.String()))
	}
	if n <= 0 {
		return defaultDevicePollInterval
	}
	return min(n, maxDevicePollInterval)
}

// HandleDeviceStart requests a new device code from auth.openai.com using raw auth headers.
func (s *Service) HandleDeviceStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	call, refused := s.StartCall(req)
	if refused != nil {
		return refused, nil
	}
	a, err := s.postRawAuthJSON(ctx, call, s.ep.Auth+"/api/accounts/deviceauth/usercode", map[string]string{"client_id": CodexClientID})
	if err != nil {
		return sendFailedResponse(err), nil
	}
	if a.status == http.StatusNotFound {
		return flowError("device_auth_disabled", "device code login is not enabled for this ChatGPT account or workspace: turn on Device code authorization in ChatGPT Settings → Security (a workspace admin must allow it) / 该 ChatGPT 账号或工作区未开启设备码登录：请在 ChatGPT 设置 → 安全 中开启“设备码授权”（企业工作区需管理员开启）"), nil
	}
	if !a.ok() {
		return upstreamError("upstream_error", "device code request failed / 申请设备码失败 ("+a.describe()+")"), nil
	}
	deviceAuthID := strings.TrimSpace(gjson.GetBytes(a.body, "device_auth_id").String())
	userCode := strings.TrimSpace(gjson.GetBytes(a.body, "user_code").String())
	if userCode == "" {
		userCode = strings.TrimSpace(gjson.GetBytes(a.body, "usercode").String())
	}
	if deviceAuthID == "" || userCode == "" || strings.IndexFunc(userCode, unicode.IsControl) >= 0 {
		return upstreamError("upstream_error", "the device code answer has no valid device_auth_id or user_code / 设备码响应缺少合法的 device_auth_id 或 user_code"), nil
	}
	sess := deviceSession{
		DeviceAuthID: deviceAuthID,
		UserCode:     userCode,
		Interval:     parseDeviceInterval(gjson.GetBytes(a.body, "interval")),
		ExpiresAt:    s.now().Add(deviceSessionTTL).Unix(),
	}
	sessionID, err := s.newSession(ctx, KVDeviceNamespace, req, sess, deviceSessionTTL)
	if err != nil {
		return sessionNotStored(err), nil
	}
	return pluginsdk.DataResponse(DeviceStartResponse{
		SessionID:       sessionID,
		VerificationURL: s.ep.Auth + "/codex/device",
		UserCode:        userCode,
		Interval:        sess.Interval,
		ExpiresIn:       int(deviceSessionTTL / time.Second),
	}), nil
}

// HandleDevicePoll polls auth.openai.com once under a session lock and exchanges on approval.
func (s *Service) HandleDevicePoll(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in sessionRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	id := strings.TrimSpace(in.SessionID)
	if id == "" {
		return errNoSession(), nil
	}
	call, refused := s.ReadCall(req)
	if refused != nil {
		return refused, nil
	}
	h := s.host()
	if h == nil {
		return errNotReady(), nil
	}
	found, err := s.loadSession(ctx, KVDeviceNamespace, id, req, new(deviceSession))
	if err != nil {
		return sessionUnreadable(err), nil
	}
	if !found {
		return deviceExpiredResponse(), nil
	}
	lock, ok, err := h.Locks().TryAcquire(ctx, PollLockName(id), devicePollLockTTL)
	if err != nil {
		s.log().Warn("codex: lock the device code session", "error", err.Error())
		return pluginsdk.Unavailable("lock the session / 锁定会话失败: " + err.Error()), nil
	}
	if !ok {
		return pollAnswer(DevicePollResponse{Status: pollStatusPending}), nil
	}
	defer s.releaseLock(ctx, lock)
	return s.pollDeviceUnderLock(ctx, req, id, call), nil
}

func (s *Service) pollDeviceUnderLock(ctx context.Context, req *pluginv1.HTTPRequest, id string, call RouteCall) *pluginv1.HTTPResponse {
	var sess deviceSession
	found, err := s.loadSession(ctx, KVDeviceNamespace, id, req, &sess)
	if err != nil {
		return sessionUnreadable(err)
	}
	now := s.now()
	if !found || now.Unix() >= sess.ExpiresAt {
		if found {
			s.deleteEntry(ctx, KVDeviceNamespace, id)
		}
		return deviceExpiredResponse()
	}
	pending := func(msg string) *pluginv1.HTTPResponse {
		return pollAnswer(DevicePollResponse{Status: pollStatusPending, Interval: sess.Interval, Message: msg})
	}
	if sess.LastPollMs > 0 && now.UnixMilli()-sess.LastPollMs < int64(sess.Interval-1)*1000 {
		return pending("")
	}
	sess.LastPollMs = now.UnixMilli()
	ttl := max(time.Unix(sess.ExpiresAt, 0).Sub(now), time.Second)
	if err := s.saveSession(ctx, KVDeviceNamespace, id, req, sess, ttl); err != nil {
		return pluginsdk.Unavailable("store the session / 保存会话失败: " + err.Error())
	}

	a, err := s.postRawAuthJSON(ctx, call, s.ep.Auth+"/api/accounts/deviceauth/token", map[string]string{
		"device_auth_id": sess.DeviceAuthID,
		"user_code":      sess.UserCode,
	})
	if err != nil {
		code, detail := classifySendFailure(err)
		if code == codeProxyRefused {
			s.log().Warn("codex: device code status request refused by the core", "error", detail)
			return pending(refusedMessage(detail))
		}
		s.log().Warn("codex: device code status request failed", "error", detail)
		return pending("cannot reach the OpenAI authorization server, retrying / 暂时无法连接 OpenAI 授权服务器，稍后重试")
	}
	switch {
	case a.status == http.StatusForbidden || a.status == http.StatusNotFound:
		return pending("")
	case a.status == http.StatusTooManyRequests:
		sess.Interval = min(sess.Interval+deviceSlowDownStep, maxDevicePollInterval)
		if err := s.saveSession(ctx, KVDeviceNamespace, id, req, sess, ttl); err != nil {
			s.log().Warn("codex: store the slowed-down device code session", "error", err.Error())
		}
		return pending("")
	case !a.ok():
		s.deleteEntry(ctx, KVDeviceNamespace, id)
		s.log().Warn("codex: device code login refused", "status", a.status, "oauth_error", OAuthErrorCode(a.body))
		return pollFailed("device code login failed / 设备码登录失败 (" + a.describe(sess.DeviceAuthID, sess.UserCode) + ")")
	}
	s.deleteEntry(ctx, KVDeviceNamespace, id)
	return s.exchangeDeviceCode(ctx, call, a)
}

func (s *Service) exchangeDeviceCode(ctx context.Context, call RouteCall, approval authAnswer) *pluginv1.HTTPResponse {
	code := strings.TrimSpace(gjson.GetBytes(approval.body, "authorization_code").String())
	verifier := strings.TrimSpace(gjson.GetBytes(approval.body, "code_verifier").String())
	if code == "" || verifier == "" {
		s.log().Warn("codex: device code approval without authorization_code or code_verifier")
		return pollFailed("the approval answer has no authorization_code or code_verifier / 授权响应缺少 authorization_code 或 code_verifier")
	}
	c, f := s.redeemCode(ctx, "device code", call, code, verifier, s.ep.Auth+"/deviceauth/callback")
	if f == nil {
		return pollAnswer(DevicePollResponse{Status: pollStatusDone, Credentials: &c})
	}
	if f.code == codeProxyRefused {
		return pollFailed(refusedRestartMessage(f.msg))
	}
	return pollFailed(f.msg)
}

func pollAnswer(r DevicePollResponse) *pluginv1.HTTPResponse { return pluginsdk.DataResponse(r) }

func pollFailed(msg string) *pluginv1.HTTPResponse {
	return pollAnswer(DevicePollResponse{Status: pollStatusError, Message: msg})
}

func deviceExpiredResponse() *pluginv1.HTTPResponse {
	return pollAnswer(DevicePollResponse{Status: pollStatusExpired, Message: "the device code expired; start again / 设备码已过期，请重新开始"})
}
