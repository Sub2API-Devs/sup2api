// Package bridgetest is a Go stand-in for `sub2api-codex-cli serve`, used only by tests. It speaks the same local
// wire protocol as the Rust bridge (GET /healthz, POST /http, GET /ws, wire_tap NDJSON lines) and forwards calls to
// test servers with plain net/http.
//
// Like the Rust bridge it keeps no cookies: Set-Cookie values are reported through wire_tap, and the hub engine
// sends them back in the Cookie header of the account. Differences from the Rust bridge: no TLS fingerprints, no
// SSRF policy, no request compression, no encrypted_rectify, and no per-stream turn_started/turn_done lines.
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

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
)

const (
	internalHeaderPrefix = "x-sub2api-"
	obsCtxHeader         = "x-sub2api-codex-obs-ctx"
	imageStreamHeader    = "x-sub2api-codex-image-stream"
	wsMaxConnsHeader     = "x-sub2api-codex-ws-max-conns"
	obsCtxMetadataKey    = "__sub2api_obs_ctx"
)

var userinfoRegex = regexp.MustCompile(`://[^/\s?#]*@`)

// requestSpec mirrors HttpRequestSpec of next/codex-cli (X-Sub2api-Bridge-Meta).
type requestSpec struct {
	Method          string      `json:"method"`
	URL             string      `json:"url"`
	Headers         [][2]string `json:"headers"`
	Proxy           string      `json:"proxy"`
	FollowRedirects bool        `json:"follow_redirects"`
	CookieScope     string      `json:"cookie_scope"`
	Ephemeral       bool        `json:"ephemeral"`
}

// responseMeta mirrors HttpResponseMeta of next/codex-cli (X-Sub2api-Bridge-Resp).
type responseMeta struct {
	Status  int         `json:"status"`
	Version string      `json:"version"`
	Headers [][2]string `json:"headers"`
}

// Handler serves the bridge protocol. Create it with NewHandler and Close it to end open WebSocket relays.
type Handler struct {
	token  string
	tap    func(line []byte)
	ctx    context.Context
	cancel context.CancelFunc

	mu         sync.Mutex
	transports map[poolKey]*http.Transport
	wsConns    map[string]int
	wsSeq      int
}

// NewHandler returns a bridge handler that accepts token and passes each wire_tap line to tap.
func NewHandler(token string, tap func(line []byte)) *Handler {
	ctx, cancel := context.WithCancel(context.Background())
	return &Handler{
		token:      token,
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
		writeError(w, http.StatusUnauthorized, "unauthorized bridge call")
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /healthz":
		_, _ = w.Write([]byte("ok"))
	case "POST /http":
		h.serveSpec(w, r, h.serveHTTPCall)
	case "GET /ws":
		h.serveSpec(w, r, h.serveWS)
	default:
		writeError(w, http.StatusNotFound, "unknown bridge endpoint")
	}
}

func (h *Handler) serveSpec(w http.ResponseWriter, r *http.Request, serve func(http.ResponseWriter, *http.Request, requestSpec)) {
	spec, err := decodeSpec(r.Header.Get(bridge.HeaderBridgeMeta))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	serve(w, r, spec)
}

func decodeSpec(encoded string) (requestSpec, error) {
	var spec requestSpec
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return spec, fmt.Errorf("decode bridge meta base64: %w", err)
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return spec, fmt.Errorf("decode bridge meta json: %w", err)
	}
	return spec, nil
}

// setResponseMeta attaches the upstream answer's status and headers to the local answer.
func setResponseMeta(w http.ResponseWriter, status int, proto string, header http.Header) {
	meta := responseMeta{Status: status, Version: proto, Headers: [][2]string{}}
	for name, values := range header {
		for _, v := range values {
			meta.Headers = append(meta.Headers, [2]string{strings.ToLower(name), v})
		}
	}
	raw, _ := json.Marshal(meta)
	w.Header().Set(bridge.HeaderBridgeResp, base64.RawURLEncoding.EncodeToString(raw))
}

func writeError(w http.ResponseWriter, status int, msg string) {
	clean := userinfoRegex.ReplaceAllString(msg, "://***@")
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

// header returns the first value of a spec header, trimmed.
func (s requestSpec) header(name string) string {
	for _, kv := range s.Headers {
		if strings.EqualFold(kv[0], name) {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

// upstreamHeader returns the headers to send upstream: everything but the internal x-sub2api-* ones.
func (s requestSpec) upstreamHeader() http.Header {
	out := make(http.Header, len(s.Headers))
	for _, kv := range s.Headers {
		if !strings.HasPrefix(strings.ToLower(kv[0]), internalHeaderPrefix) {
			out.Add(kv[0], kv[1])
		}
	}
	return out
}
