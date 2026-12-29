package account

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	defaultDevicePollInterval = 5
	maxDevicePollInterval     = 60
	defaultDeviceExpiresIn    = 900
	devicePollLockTTL         = 50 * time.Second

	pollStatusPending = "pending"
	pollStatusDone    = "done"
	pollStatusExpired = "expired"
	pollStatusError   = "error"
)

// DeviceStartRequest is the body of POST /auth/device/start.
type DeviceStartRequest struct {
	HubAuthOptions
}

// DeviceStartResponse answers POST /auth/device/start.
type DeviceStartResponse struct {
	SessionID       string `json:"session_id"`
	VerificationURL string `json:"verification_url"`
	UserCode        string `json:"user_code"`
	Interval        int    `json:"interval"`
	ExpiresIn       int    `json:"expires_in"`
}

// DevicePollRequest is the body of POST /auth/device/poll.
type DevicePollRequest struct {
	HubAuthOptions
	SessionID string `json:"session_id"`
}

// DevicePollResponse answers POST /auth/device/poll.
type DevicePollResponse struct {
	Status      string       `json:"status"`
	Credentials *Credentials `json:"credentials,omitempty"`
	Message     string       `json:"message,omitempty"`
	Interval    int          `json:"interval,omitempty"`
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

// HandleDeviceStart delegates device-code session creation to codex-hub.
func (s *Service) HandleDeviceStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	hubBase, hubKey, bad := s.requireAdminCallerAndHub(req)
	if bad != nil {
		return bad, nil
	}
	var in DeviceStartRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	if bad := s.resolveOuterProxyTicket(ctx, req, &in.HubAuthOptions); bad != nil {
		return bad, nil
	}
	r, skipMode, bad := s.postHubAuthStart(ctx, req, hubBase, hubKey, HubOAuthDeviceStartPath, in.HubAuthOptions)
	if bad != nil {
		return bad, nil
	}
	data := hubData(r.GetBody())
	sessionID := strings.TrimSpace(data.Get("session_id").Str)
	verifyURL := strings.TrimSpace(data.Get("verification_url").Str)
	userCode := cmp.Or(strings.TrimSpace(data.Get("user_code").Str), strings.TrimSpace(data.Get("usercode").Str))
	if sessionID == "" || verifyURL == "" || userCode == "" || strings.IndexFunc(userCode, unicode.IsControl) >= 0 {
		return upstreamError("upstream_error", "Codex Hub returned incomplete device code response / Codex Hub 返回的设备码信息不完整"), nil
	}
	expIn := int(data.Get("expires_in").Int())
	if expIn <= 0 {
		expIn = defaultDeviceExpiresIn
	}
	if bad := s.storeAuthSession(ctx, req, authFlowDevice, sessionID, in.AccountID, skipMode, subhubclient.DeviceSessionTTL); bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(DeviceStartResponse{
		SessionID:       sessionID,
		VerificationURL: verifyURL,
		UserCode:        userCode,
		Interval:        parseDeviceInterval(data.Get("interval")),
		ExpiresIn:       expIn,
	}), nil
}

// HandleDevicePoll polls codex-hub once under a per-session cluster lock and maps done credentials.
func (s *Service) HandleDevicePoll(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	hubBase, hubKey, bad := s.requireAdminCallerAndHub(req)
	if bad != nil {
		return bad, nil
	}
	var in DevicePollRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	sessionID := strings.TrimSpace(in.SessionID)
	if sessionID == "" {
		return errNoSession(), nil
	}
	skipMode, bad := s.verifyAuthSession(ctx, req, authFlowDevice, sessionID, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	if bad := s.resolveOuterProxyTicket(ctx, req, &in.HubAuthOptions); bad != nil {
		return bad, nil
	}
	payload, _, bad := s.prepareHubAuthPayload(ctx, req, in.HubAuthOptions, map[string]any{"session_id": sessionID}, skipMode)
	if bad != nil {
		return bad, nil
	}
	lock, ok, err := s.host().Locks().TryAcquire(ctx, PollLockName(sessionID), devicePollLockTTL)
	if err != nil {
		s.log().Warn("codex: lock the device code session", "error", err.Error())
		return pluginsdk.Unavailable("lock the session / 锁定会话失败: " + err.Error()), nil
	}
	if !ok {
		return pluginsdk.DataResponse(DevicePollResponse{Status: pollStatusPending}), nil
	}
	defer s.releaseLock(ctx, lock)

	r, err := s.fetchHubJSON(ctx, "POST", hubBase+HubOAuthDevicePollPath, hubKey, payload)
	if err != nil || r.GetStatus() == 0 {
		return pluginsdk.DataResponse(DevicePollResponse{
			Status:  pollStatusPending,
			Message: "cannot reach Codex Hub, retrying / 暂时无法连接 Codex Hub，稍后重试",
		}), nil
	}
	if failResp := hubFailure(r, nil, hubKey, in.ProxyURL); failResp != nil {
		return failResp, nil
	}
	return s.parseHubDevicePollResponse(ctx, sessionID, hubData(r.GetBody())), nil
}

func (s *Service) parseHubDevicePollResponse(ctx context.Context, sessionID string, data gjson.Result) *pluginv1.HTTPResponse {
	st := strings.ToLower(strings.TrimSpace(data.Get("status").Str))
	msg := strings.TrimSpace(data.Get("message").Str)
	var interval int
	if iv := data.Get("interval"); iv.Exists() {
		interval = parseDeviceInterval(iv)
	}
	switch st {
	case "", pollStatusPending:
		return pluginsdk.DataResponse(DevicePollResponse{Status: pollStatusPending, Interval: interval, Message: msg})
	case pollStatusExpired:
		s.deleteAuthSession(ctx, authFlowDevice, sessionID)
		return pluginsdk.DataResponse(DevicePollResponse{
			Status:  pollStatusExpired,
			Message: cmp.Or(msg, "the device code expired; start again / 设备码已过期，请重新开始"),
		})
	case pollStatusError:
		return pluginsdk.DataResponse(DevicePollResponse{
			Status:  pollStatusError,
			Message: cmp.Or(msg, "device code login failed / 设备码登录失败"),
		})
	case pollStatusDone:
		creds, bad := s.credentialsFromHubPayload(data, "")
		if bad != nil {
			return bad
		}
		s.deleteAuthSession(ctx, authFlowDevice, sessionID)
		return pluginsdk.DataResponse(DevicePollResponse{Status: pollStatusDone, Credentials: &creds})
	default:
		return pluginsdk.DataResponse(DevicePollResponse{Status: pollStatusError, Message: "unknown device poll status: " + st})
	}
}
