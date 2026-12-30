package grokbuild

import (
	"cmp"
	"context"
	"strings"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	flowDevice = "device"

	defaultPollInterval = 5
	maxPollInterval     = 60
	defaultDeviceExpiry = 900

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
	c, bad := p.beginAuth(ctx, req, in.authOptions, subhubclient.AuthSession{})
	if bad != nil {
		return bad, nil
	}
	c.Payload["team"] = in.Team
	data, bad := postAuth(ctx, c, hubDeviceStartPath)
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
	if bad := c.SaveSession(ctx, req, flowDevice, out.SessionID, subhubclient.DeviceSessionTTL); bad != nil {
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

// POST /auth/device/poll asks the hub once.
func (p *Plugin) handleDevicePoll(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in struct {
		authOptions
		SessionID string `json:"session_id"`
	}
	if bad := decodeBody(req, &in); bad != nil {
		return bad, nil
	}
	session, bad := p.auth.Session(ctx, req, flowDevice, in.SessionID, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	c, bad := p.beginAuth(ctx, req, in.authOptions, session)
	if bad != nil {
		return bad, nil
	}
	c.Payload["session_id"] = in.SessionID
	r, pending, bad := c.Poll(ctx, hubDevicePollPath, in.SessionID)
	if bad != nil {
		return bad, nil
	}
	if pending {
		return pluginsdk.DataResponse(devicePoll{Status: pollPending, Interval: defaultPollInterval}), nil
	}
	return p.pollAnswer(ctx, session, hubData(r)), nil
}

func (p *Plugin) pollAnswer(ctx context.Context, session subhubclient.AuthSession, data gjson.Result) *pluginv1.HTTPResponse {
	msg := strings.TrimSpace(data.Get("message").Str)
	switch st := strings.ToLower(data.Get("status").Str); st {
	case pollPending:
		return pluginsdk.DataResponse(devicePoll{Status: pollPending, Interval: pollInterval(data), Message: msg})
	case pollExpired:
		p.auth.End(ctx, session)
		return pluginsdk.DataResponse(devicePoll{Status: st, Message: cmp.Or(msg, "the device code expired; start again / 设备码已过期，请重新开始")})
	case pollDenied, pollError:
		p.auth.End(ctx, session)
		return pluginsdk.DataResponse(devicePoll{Status: pollDenied, Message: cmp.Or(msg, "the authorization was denied / 授权被拒绝")})
	case pollDone, "complete", "completed":
		done, bad := readAuthorized(data)
		if bad != nil {
			return bad
		}
		p.auth.End(ctx, session)
		return pluginsdk.DataResponse(devicePoll{Status: pollDone, authorizedAccount: done})
	}
	return incompleteAnswer()
}
