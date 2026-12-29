package grok

import "github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"

// Headers is a request header list in wire order.
type Headers [][2]string

func (h *Headers) add(name, value string) {
	if value != "" && paramoverride.ValidHeaderValue(value) {
		*h = append(*h, [2]string{name, value})
	}
}

// Internal headers for sub2api-grok-cli; it removes them before sending. The Hub keeps sessions and cookies itself, so
// the helper must neither replace the conversation IDs nor add cookies.
var bridgeControl = Headers{{"x-sub2api-grok-pool-size", "0"}, {"x-sub2api-grok-caller-cookies", "1"}}

// Session is the conversation a model call belongs to. All values are UUIDs.
type Session struct {
	ConversationID string
	SessionID      string
	AgentID        string
	RequestID      string
	Model          string // of the request; only the CLI's own backend is told
}

// APICall describes the headers of a call with an account's access token.
type APICall struct {
	Target      string
	AccessToken string
	UserID      string
	Client      ClientIdentity // resolved
	Accept      string
	ContentType string
	Billing     bool
	Session     *Session // only of model calls
}

// APIHeaders returns the headers of c in the order of the official client.
func (e Endpoints) APIHeaders(c APICall) Headers {
	var h Headers
	h.add("authorization", "Bearer "+c.AccessToken)
	h.add("user-agent", c.Client.UserAgent)
	h.add("accept", c.Accept)
	h.add("content-type", c.ContentType)
	cliProxy := e.IsCLIProxy(c.Target)
	if cliProxy {
		h.add("x-authenticateresponse", authResponse)
		h.add("x-xai-token-auth", tokenAuth)
	}
	h.add("x-grok-client-version", c.Client.Version)
	h.add("x-grok-client-identifier", c.Client.Identifier)
	h.add("x-grok-client-mode", clientMode)
	h.add("x-grok-user-id", c.UserID)
	if c.Billing {
		h.add("x-userid", c.UserID)
	}
	if s := c.Session; s != nil {
		h.add("x-grok-conv-id", s.ConversationID)
		h.add("x-grok-session-id", s.SessionID)
		h.add("x-grok-agent-id", s.AgentID)
		h.add("x-grok-req-id", s.RequestID)
		if cliProxy {
			h.add("x-grok-model-override", s.Model)
		}
	}
	return append(h, bridgeControl...)
}

// TokenHeaders returns the headers of a refresh or code exchange at the authorization server.
func TokenHeaders(client ClientIdentity) Headers {
	var h Headers
	h.add("user-agent", client.UserAgent)
	h.add("accept", jsonType)
	h.add("content-type", formType)
	h.add("x-grok-client-version", client.Version)
	h.add("x-grok-client-identifier", client.Identifier)
	return append(h, bridgeControl...)
}

// DeviceHeaders returns the headers of a device authorization call, which also names the surface.
func DeviceHeaders(client ClientIdentity) Headers {
	h := TokenHeaders(client)
	n := len(h) - len(bridgeControl)
	return append(h[:n:n], append(Headers{{"x-grok-client-surface", clientSurface}}, bridgeControl...)...)
}

// BrowserHeaders returns the headers of a page or form request made with a web login. It names no CLI client: a
// browser sends none of the CLI's headers.
func BrowserHeaders(cookie string, form bool) Headers {
	var h Headers
	h.add("user-agent", browserUserAgent)
	if form {
		h.add("content-type", formType)
	}
	h.add("cookie", cookie)
	return append(h, bridgeControl...)
}

// SSODeviceHeaders returns the headers of the device call that starts a web login conversion.
func SSODeviceHeaders(client ClientIdentity, cookie string) Headers {
	client.UserAgent = browserUserAgent
	h := TokenHeaders(client)
	h.add("cookie", cookie)
	return h
}
