package grokbuild

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	flowDevice = "device"

	defaultPollInterval = 5
	maxPollInterval     = 60
	defaultDeviceExpiry = 900
	pollLockTTL         = 50 * time.Second
	lockReleaseTimeout  = 5 * time.Second

	pollPending = "pending"
	pollDone    = "done"
	pollExpired = "expired"
	pollDenied  = "denied"
	// pollError is how grok-hub ends an authorization that was denied or
	// cannot succeed any more.
	pollError = "error"
)

type deviceStart struct {
	SessionID               string `json:"session_id"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete,omitempty"`
	Interval                int64  `json:"interval"`
	ExpiresIn               int64  `json:"expires_in"`
}

type devicePoll struct {
	Status   string `json:"status"`
	Interval int64  `json:"interval,omitempty"`
	Message  string `json:"message,omitempty"`
	*authorizedAccount
}

// POST /auth/device/start
func (p *Plugin) handleDeviceStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in struct {
		authOptions
		Team bool `json:"team"`
	}
	if bad := decodeBody(req, &in); bad != nil {
		return bad, nil
	}
	c, bad := p.newAuthCall(ctx, req, in.authOptions, false)
	if bad != nil {
		return bad, nil
	}
	c.payload["team"] = in.Team
	data, bad := p.post(ctx, c, hubDeviceStartPath)
	if bad != nil {
		return bad, nil
	}
	out := deviceStart{
		SessionID: data.Get("session_id").Str, UserCode: data.Get("user_code").Str,
		VerificationURI:         cmp.Or(data.Get("verification_uri").Str, data.Get("verification_url").Str),
		VerificationURIComplete: data.Get("verification_uri_complete").Str,
		Interval:                pollInterval(data), ExpiresIn: data.Get("expires_in").Int(),
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = defaultDeviceExpiry
	}
	if !isWebURL(out.VerificationURIComplete) {
		out.VerificationURIComplete = ""
	}
	if out.SessionID == "" || out.UserCode == "" || !isWebURL(out.VerificationURI) {
		return incompleteAnswer(), nil
	}
	if bad := p.saveSession(ctx, req, subhubclient.AuthSession{Flow: flowDevice, SessionID: out.SessionID, AccountID: in.AccountID}, c); bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(out), nil
}

func pollInterval(data gjson.Result) int64 {
	if n := data.Get("interval").Int(); n > 0 {
		return min(n, maxPollInterval)
	}
	return defaultPollInterval
}

// POST /auth/device/poll asks the hub once. One poll of a session runs at a
// time in the whole cluster: the hub gives out the finished account once.
func (p *Plugin) handleDevicePoll(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in struct {
		authOptions
		SessionID string `json:"session_id"`
	}
	if bad := decodeBody(req, &in); bad != nil {
		return bad, nil
	}
	detached, bad := p.verifySession(ctx, req, flowDevice, in.SessionID, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	c, bad := p.newAuthCall(ctx, req, in.authOptions, detached)
	if bad != nil {
		return bad, nil
	}
	c.payload["session_id"] = in.SessionID
	lock, ok, err := p.host().Locks().TryAcquire(ctx, pollLockName(in.SessionID), pollLockTTL)
	if err != nil {
		return pluginsdk.Unavailable("cannot lock the session / 锁定会话失败: " + status.Convert(err).Message()), nil
	}
	if !ok {
		return pluginsdk.DataResponse(devicePoll{Status: pollPending, Interval: defaultPollInterval}), nil
	}
	defer p.release(ctx, lock)
	data, bad := p.post(ctx, c, hubDevicePollPath)
	if bad.GetStatus() == http.StatusBadGateway || bad.GetStatus() == http.StatusServiceUnavailable {
		// The user may already have approved: a hub that is away for a
		// moment must not end the flow.
		return pluginsdk.DataResponse(devicePoll{Status: pollPending, Interval: defaultPollInterval,
			Message: "Grok Hub did not answer, trying again / Grok Hub 暂未响应，稍后重试"}), nil
	}
	if bad != nil {
		return bad, nil
	}
	return p.pollAnswer(ctx, in.SessionID, data), nil
}

func (p *Plugin) pollAnswer(ctx context.Context, sessionID string, data gjson.Result) *pluginv1.HTTPResponse {
	msg := strings.TrimSpace(data.Get("message").Str)
	switch st := strings.ToLower(data.Get("status").Str); st {
	case pollPending:
		return pluginsdk.DataResponse(devicePoll{Status: pollPending, Interval: pollInterval(data), Message: msg})
	case pollExpired:
		p.endSession(ctx, flowDevice, sessionID)
		return pluginsdk.DataResponse(devicePoll{Status: st, Message: cmp.Or(msg, "the device code expired; start again / 设备码已过期，请重新开始")})
	case pollDenied, pollError:
		p.endSession(ctx, flowDevice, sessionID)
		return pluginsdk.DataResponse(devicePoll{Status: pollDenied, Message: cmp.Or(msg, "the authorization was denied / 授权被拒绝")})
	case pollDone, "complete", "completed":
		done, bad := readAuthorized(data)
		if bad != nil {
			return bad
		}
		p.endSession(ctx, flowDevice, sessionID)
		return pluginsdk.DataResponse(devicePoll{Status: pollDone, authorizedAccount: done})
	}
	return incompleteAnswer()
}

func pollLockName(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return "grok_device_poll:" + hex.EncodeToString(sum[:16])
}

func (p *Plugin) release(ctx context.Context, l *pluginsdk.Lock) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockReleaseTimeout)
	defer cancel()
	if err := l.Release(ctx); err != nil {
		p.log().WarnContext(ctx, "grok: release a lock", "lock", l.Name(), "error", err.Error())
	}
}
