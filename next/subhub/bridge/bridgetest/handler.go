// Package bridgetest is a Go stand-in for a Hub's transport helper, used only by tests. It speaks the real local wire
// protocol (GET /healthz, POST /http, GET /ws, NDJSON stdout lines) and forwards calls to test servers with plain
// net/http. What only one platform's helper does is injected through Options.
//
// It keeps no cookies: an upstream's Set-Cookie values are visible to Options.StdoutEvent. Differences from the real
// helpers: no TLS fingerprints, no SSRF policy and no request compression.
package bridgetest

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

const defaultInternalHeaderPrefix = "x-sub2api-"

// Options injects platform behavior. The zero value is a plain forwarding bridge.
type Options struct {
	// InternalHeaderPrefix marks the headers meant for the helper, which never go upstream (default "x-sub2api-").
	InternalHeaderPrefix string
	// WSMaxConnsHeader names the internal header limiting the WebSocket connections of one cookie scope.
	WSMaxConnsHeader string
	// HTTP and WS may answer a call themselves, without any upstream; they return whether they did. SetResponseMeta
	// and WriteError build such answers.
	HTTP func(w http.ResponseWriter, r *http.Request, call Call) bool
	WS   func(w http.ResponseWriter, r *http.Request, call Call) bool
	// HTTPAnswer may write the answer for an upstream response itself; it returns whether it did.
	HTTPAnswer func(w http.ResponseWriter, call Call, resp *http.Response) bool
	// ClientFrame rewrites text frames on their way upstream.
	ClientFrame func(frame []byte) ([]byte, error)
	// StdoutEvent turns what happened into a stdout line, a JSON object; nil prints nothing.
	StdoutEvent func(ev Event) map[string]any
}

// EventKind says what an Event reports.
type EventKind string

const (
	// EventHeaders reports an upstream answer, including a refused WebSocket handshake.
	EventHeaders EventKind = "headers"
	// EventWSFailed reports a WebSocket dial that did not lead to a connection.
	EventWSFailed EventKind = "ws_failed"
	// EventWSClosed reports the end of a relayed WebSocket connection.
	EventWSClosed EventKind = "ws_closed"
)

// Event is one observation of the bridge.
type Event struct {
	Kind      EventKind
	Transport string // "http" or "ws"
	Call      Call
	Status    int         // zero when no upstream answered
	Header    http.Header // nil when no upstream answered
	WSConnID  string
	ErrorCode string // of EventWSFailed: "ws_local_capacity" or "transport_error"; empty for a refusal
}

var userinfoRegex = regexp.MustCompile(`://[^/\s?#]*@`)

// Call is the request metadata of one bridge call (bridge.HeaderBridgeMeta).
type Call struct {
	Method          string      `json:"method"`
	URL             string      `json:"url"`
	Headers         [][2]string `json:"headers"`
	Proxy           string      `json:"proxy"`
	FollowRedirects bool        `json:"follow_redirects"`
	CookieScope     string      `json:"cookie_scope"`
	Ephemeral       bool        `json:"ephemeral"`
}

// responseMeta is the answer metadata (bridge.HeaderBridgeResp).
type responseMeta struct {
	Status  int         `json:"status"`
	Version string      `json:"version"`
	Headers [][2]string `json:"headers"`
}

// Handler serves the bridge protocol. Create it with NewHandler and Close it to end open WebSocket relays.
type Handler struct {
	token  string
	opts   Options
	tap    func(line []byte)
	ctx    context.Context
	cancel context.CancelFunc

	mu         sync.Mutex
	transports map[poolKey]*http.Transport
	wsConns    map[string]int
	wsSeq      int
}

// NewHandler returns a bridge handler that accepts token and passes each stdout line to tap.
func NewHandler(token string, tap func(line []byte), opts Options) *Handler {
	if opts.InternalHeaderPrefix == "" {
		opts.InternalHeaderPrefix = defaultInternalHeaderPrefix
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Handler{
		token:      token,
		opts:       opts,
		tap:        tap,
		ctx:        ctx,
		cancel:     cancel,
		transports: make(map[poolKey]*http.Transport),
		wsConns:    make(map[string]int),
	}
}

// Close ends every open WebSocket relay and idle upstream connection.
func (h *Handler) Close() {
	h.cancel()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, tr := range h.transports {
		tr.CloseIdleConnections()
	}
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(bridge.HeaderBridgeToken)), []byte(h.token)) != 1 {
		WriteError(w, http.StatusUnauthorized, "unauthorized bridge call")
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /healthz":
		_, _ = w.Write([]byte("ok"))
	case "POST /http":
		h.serveCall(w, r, h.serveHTTPCall)
	case "GET /ws":
		h.serveCall(w, r, h.serveWS)
	default:
		WriteError(w, http.StatusNotFound, "unknown bridge endpoint")
	}
}

func (h *Handler) serveCall(w http.ResponseWriter, r *http.Request, serve func(http.ResponseWriter, *http.Request, Call)) {
	call, err := decodeCall(r.Header.Get(bridge.HeaderBridgeMeta))
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	serve(w, r, call)
}

func decodeCall(encoded string) (Call, error) {
	var call Call
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return call, fmt.Errorf("decode bridge meta base64: %w", err)
	}
	if err := json.Unmarshal(raw, &call); err != nil {
		return call, fmt.Errorf("decode bridge meta json: %w", err)
	}
	return call, nil
}

// SetResponseMeta attaches the upstream answer's status and headers to the local answer.
func SetResponseMeta(w http.ResponseWriter, status int, proto string, header http.Header) {
	meta := responseMeta{Status: status, Version: proto, Headers: [][2]string{}}
	for name, values := range header {
		for _, v := range values {
			meta.Headers = append(meta.Headers, [2]string{strings.ToLower(name), v})
		}
	}
	raw, _ := json.Marshal(meta)
	w.Header().Set(bridge.HeaderBridgeResp, base64.RawURLEncoding.EncodeToString(raw))
}

// WriteError answers with a local bridge error; credentials in URLs are masked as the real helpers do.
func WriteError(w http.ResponseWriter, status int, msg string) {
	clean := userinfoRegex.ReplaceAllString(msg, "://[redacted]@")
	clean = strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return ' '
		}
		return r
	}, clean)
	w.Header().Set(bridge.HeaderBridgeError, clean)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(clean))
}

// Header returns the first value of a request header, trimmed.
func (c Call) Header(name string) string {
	for _, kv := range c.Headers {
		if strings.EqualFold(kv[0], name) {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

// upstreamHeader returns the headers to send upstream: everything but the internal ones.
func (h *Handler) upstreamHeader(call Call) http.Header {
	out := make(http.Header, len(call.Headers))
	for _, kv := range call.Headers {
		if !strings.HasPrefix(strings.ToLower(kv[0]), strings.ToLower(h.opts.InternalHeaderPrefix)) {
			out.Add(kv[0], kv[1])
		}
	}
	return out
}

func (h *Handler) emit(ev Event) {
	if h.tap == nil || h.opts.StdoutEvent == nil {
		return
	}
	if obj := h.opts.StdoutEvent(ev); obj != nil {
		line, _ := json.Marshal(obj)
		h.tap(line)
	}
}
