package grok

import (
	"cmp"

	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
)

// Headers is a request header list in wire order. sub2api-grok-cli keeps the order and only appends content-encoding
// and accept-encoding.
type Headers [][2]string

func (h *Headers) add(name, value string) {
	if value != "" && paramoverride.ValidHeaderValue(value) {
		*h = append(*h, [2]string{name, value})
	}
}

// Internal header for sub2api-grok-cli; it removes it before sending. The Hub keeps the sessions itself, so the helper
// must not replace the conversation IDs.
var bridgeControl = Headers{{"x-sub2api-grok-pool-size", "0"}}

// Session is the conversation a call belongs to. A media call only sends the session ID.
type Session struct {
	ConversationID string // equals SessionID, like in the official client
	SessionID      string
	AgentID        string
	RequestID      string
	TurnIdx        string // counts the turns of the conversation from "1"
}

// APICall describes the headers of a call with an account's access token.
type APICall struct {
	Kind        Kind
	Target      string
	AccessToken string
	UserID      string
	Email       string
	Client      ClientIdentity // resolved
	Stream      bool
	ContentType string
	Model       string   // of the request
	Session     *Session // of model and media calls
}

// APIHeaders returns the headers of c. Each kind of call has its own set and order in the official client.
func (e Endpoints) APIHeaders(c APICall) Headers {
	var h Headers
	switch {
	case c.Kind.IsMedia():
		h = c.media()
	case c.Kind.HasSession():
		h = c.sampling(e.IsCLIProxy(c.Target))
	default:
		h = c.query(e.IsCLIProxy(c.Target))
	}
	return append(h, bridgeControl...)
}

// sampling is what the SamplingClient sends.
func (c APICall) sampling(cliProxy bool) Headers {
	var h Headers
	h.add("content-type", c.ContentType)
	h.add("user-agent", c.Client.UserAgent)
	if cliProxy {
		h.add("x-xai-token-auth", tokenAuth)
		h.add("x-authenticateresponse", authResponse)
	}
	h.add("x-grok-client-mode", clientMode)
	h.add("x-grok-client-version", c.Client.Version)
	h.add("x-grok-user-id", c.UserID)
	s := cmp.Or(c.Session, &Session{})
	h.add("x-grok-conv-group-id", ConversationGroupID(s.ConversationID))
	h.add("x-grok-client-identifier", c.Client.Identifier)
	h.add("authorization", "Bearer "+c.AccessToken)
	h.add("x-grok-conv-id", s.ConversationID)
	h.add("x-grok-req-id", s.RequestID)
	h.add("x-grok-model-override", c.Model)
	h.add("x-grok-session-id", s.SessionID)
	h.add("x-grok-agent-id", s.AgentID)
	h.add("x-grok-turn-idx", s.TurnIdx)
	h.add("accept", c.Kind.Accept(c.Stream))
	if c.Stream && c.Kind == KindResponses {
		// They make xAI send response.doom_loop_check events, which the engine keeps from the caller.
		h.add("x-grok-doom-loop-check", "1024")
		h.add("x-grok-exact-repetition-check", "64")
	}
	return h
}

// query is what the billing and model list requests send. A check of the way to xAI has no token.
func (c APICall) query(cliProxy bool) Headers {
	var h Headers
	if c.AccessToken != "" {
		h.add("authorization", "Bearer "+c.AccessToken)
	}
	if cliProxy {
		h.add("x-xai-token-auth", tokenAuth)
	}
	h.add("x-userid", c.UserID)
	h.add("x-grok-client-version", c.Client.Version)
	h.add("x-grok-client-mode", clientMode)
	if c.Kind == KindModels {
		h.add("x-email", c.Email)
	}
	h.add("accept", anyType)
	h.add("user-agent", c.Client.UserAgent)
	return h
}

// media is what the image and video tools send. The two have clients of their own in the official client, which differ
// in where the content type goes; the one for videos even sends it when it asks for the state of a video.
func (c APICall) media() Headers {
	var h Headers
	if c.Kind != KindVideos && c.Kind != KindVideoStatus {
		h.add("content-type", c.ContentType)
	}
	h.add("authorization", "Bearer "+c.AccessToken)
	if c.Session != nil {
		h.add("x-grok-session-id", c.Session.SessionID)
	}
	if c.Kind == KindVideos {
		h.add("content-type", c.ContentType)
	}
	h.add("accept", c.Kind.Accept(c.Stream))
	if c.Kind == KindVideoStatus {
		h.add("content-type", "application/json")
	}
	h.add("user-agent", mediaUserAgent+cmp.Or(c.Client.Version, DefaultClientVersion))
	h.add("x-grok-client-version", c.Client.Version)
	h.add("x-grok-client-identifier", c.Client.Identifier)
	if isCLIProxyHost(c.Target) {
		h.add("x-xai-token-auth", tokenAuth)
		h.add("x-authenticateresponse", authResponse)
		h.add("x-grok-client-mode", clientMode)
	}
	return h
}

// RefreshHeaders returns the headers of a token refresh.
func RefreshHeaders(client ClientIdentity) Headers {
	var h Headers
	h.form(client)
	return append(h, bridgeControl...)
}

// ExchangeHeaders returns the headers that redeem an authorization code.
func ExchangeHeaders(client ClientIdentity) Headers {
	var h Headers
	h.add("x-grok-client-version", client.Version)
	h.form(client)
	return append(h, bridgeControl...)
}

// DeviceHeaders returns the headers of both device authorization calls.
func DeviceHeaders(client ClientIdentity) Headers {
	var h Headers
	h.add("x-grok-client-version", client.Version)
	h.add("x-grok-client-surface", clientSurface)
	h.form(client)
	return append(h, bridgeControl...)
}

func (h *Headers) form(client ClientIdentity) {
	h.add("content-type", formType)
	h.add("accept", anyType)
	h.add("user-agent", client.UserAgent)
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
