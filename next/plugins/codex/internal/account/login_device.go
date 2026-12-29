package account

import (
	"cmp"
	"context"
	"strconv"
	"strings"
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

	pollStatusPending = "pending"
	pollStatusDone    = "done"
	pollStatusExpired = "expired"
	pollStatusError   = "error"
)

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
	var in HubAuthOptions
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	call, bad := s.beginAuth(ctx, req, in, map[string]any{}, subhubclient.AuthSession{})
	if bad != nil {
		return bad, nil
	}
	r, bad := call.Post(ctx, HubOAuthDeviceStartPath)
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
	if bad := call.SaveSession(ctx, req, authFlowDevice, sessionID, subhubclient.DeviceSessionTTL); bad != nil {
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

// HandleDevicePoll polls codex-hub once for the whole cluster and maps done credentials.
func (s *Service) HandleDevicePoll(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in DevicePollRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	sessionID := strings.TrimSpace(in.SessionID)
	session, bad := s.auth.Session(ctx, req, authFlowDevice, sessionID, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	call, bad := s.beginAuth(ctx, req, in.HubAuthOptions, map[string]any{"session_id": sessionID}, session)
	if bad != nil {
		return bad, nil
	}
	r, pending, bad := call.Poll(ctx, HubOAuthDevicePollPath, sessionID)
	if bad != nil {
		return bad, nil
	}
	if pending {
		return pluginsdk.DataResponse(DevicePollResponse{Status: pollStatusPending}), nil
	}
	return s.parseHubDevicePollResponse(ctx, session, hubData(r.GetBody())), nil
}

func (s *Service) parseHubDevicePollResponse(ctx context.Context, session subhubclient.AuthSession, data gjson.Result) *pluginv1.HTTPResponse {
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
		s.auth.End(ctx, session)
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
		creds, bad := s.credentialsFromHubPayload(data)
		if bad != nil {
			return bad
		}
		s.auth.End(ctx, session)
		return pluginsdk.DataResponse(DevicePollResponse{Status: pollStatusDone, Credentials: &creds})
	default:
		return pluginsdk.DataResponse(DevicePollResponse{Status: pollStatusError, Message: "unknown device poll status: " + st})
	}
}
