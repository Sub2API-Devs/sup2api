package bridge

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	// Bridge hop HTTP headers matching next/server/internal/clitransport.
	HeaderBridgeToken = "X-Sub2api-Bridge-Token"
	HeaderBridgeMeta  = "X-Sub2api-Bridge-Meta"
	HeaderBridgeResp  = "X-Sub2api-Bridge-Resp"
	HeaderBridgeError = "X-Sub2api-Bridge-Error"

	// LocalCapacityPrefix and LocalStatePrefix mark non-upstream local refusals.
	LocalCapacityPrefix = "local capacity: "
	LocalStatePrefix    = "local state: "

	imageStreamHeader = "x-sub2api-codex-image-stream"
	wsMaxConnsHeader  = "x-sub2api-codex-ws-max-conns"
)

// ErrLocalTransport marks errors originating from CLI subprocess crash, local socket dial failure,
// or non-WebSocket local bridge state before reaching upstream.
var ErrLocalTransport = errors.New("bridge: local upstream transport error")

// ErrLocalWSCapacity marks local WebSocket connection capacity exhaustion (per-account ws_max_connections
// or local WS relay semaphore full) without wrapping ErrLocalTransport.
var ErrLocalWSCapacity = errors.New("bridge: local websocket connection capacity exhausted")

type httpRequestSpec struct {
	Method            string      `json:"method"`
	URL               string      `json:"url"`
	Headers           [][2]string `json:"headers,omitempty"`
	Proxy             *string     `json:"proxy,omitempty"`
	FollowRedirects   bool        `json:"follow_redirects"`
	AllowPrivate      bool        `json:"allow_private"`
	AllowPrivateProxy bool        `json:"allow_private_proxy,omitempty"`
	CompressZstd      bool        `json:"compress_zstd"`
	CookieScope       *string     `json:"cookie_scope,omitempty"`
	Ephemeral         bool        `json:"ephemeral,omitempty"`
	FromBridge        bool        `json:"from_bridge,omitempty"`
}

type httpResponseMeta struct {
	Status  int         `json:"status"`
	Version string      `json:"version,omitempty"`
	Headers [][2]string `json:"headers"`
}

var zstdEncoderPool = sync.Pool{
	New: func() any {
		enc, _ := zstd.NewWriter(nil,
			zstd.WithEncoderLevel(zstd.SpeedDefault),
			zstd.WithEncoderCRC(false),
			zstd.WithSingleSegment(false),
		)
		return enc
	},
}

// ShouldCompressZstd reports whether an outbound request matches official Codex CLI zstd compression rules:
// POST JSON requests to /backend-api/codex/responses with non-empty body and no existing Content-Encoding
// (never compressing /images/*, /wham/*, or OAuth endpoints).
func ShouldCompressZstd(method, rawURL, contentType, contentEncoding string, body []byte) bool {
	if !strings.EqualFold(strings.TrimSpace(method), http.MethodPost) || len(body) == 0 {
		return false
	}
	if strings.TrimSpace(contentEncoding) != "" || !isJSONMediaType(contentType) {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Path == "" {
		return false
	}
	trimmedPath := strings.TrimRight(u.Path, "/")
	return strings.HasSuffix(trimmedPath, "/backend-api/codex/responses")
}

// CompressZstd compresses plain bytes into a Zstandard frame using a pooled encoder
// (used only in ModeDirect fallback).
func CompressZstd(plain []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(plain)/2 + 64)
	enc := zstdEncoderPool.Get().(*zstd.Encoder)
	enc.Reset(&buf)
	_, _ = enc.Write(plain)
	_ = enc.Close()
	zstdEncoderPool.Put(enc)
	return buf.Bytes()
}

func isJSONMediaType(ct string) bool {
	media, _, _ := strings.Cut(ct, ";")
	media = strings.ToLower(strings.TrimSpace(media))
	if media == "application/json" {
		return true
	}
	return strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json")
}

// ResolveCookieScope computes the per-account isolation key ("account:<id>" or "ephemeral:<rand>").
func ResolveCookieScope(accountID int64, explicitScope string, explicitEphemeral bool) (scope string, ephemeral bool) {
	if trimmed := strings.TrimSpace(explicitScope); trimmed != "" {
		return trimmed, explicitEphemeral || strings.HasPrefix(trimmed, "ephemeral:")
	}
	if accountID > 0 && !explicitEphemeral {
		return "account:" + strconv.FormatInt(accountID, 10), false
	}
	return "ephemeral:" + randomHex(8), true
}

func randomHex(numBytes int) string {
	b := make([]byte, numBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func encodeBridgeMeta(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("encode bridge metadata: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeBridgeRespMeta(encoded string) (httpResponseMeta, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return httpResponseMeta{}, errors.New("missing x-sub2api-bridge-resp metadata")
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return httpResponseMeta{}, fmt.Errorf("decode bridge response metadata base64: %w", err)
	}
	var meta httpResponseMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return httpResponseMeta{}, fmt.Errorf("decode bridge response metadata json: %w", err)
	}
	return meta, nil
}

func classifyBridgeError(errText string) error {
	if strings.HasPrefix(errText, LocalCapacityPrefix) {
		if strings.Contains(strings.ToLower(errText), "websocket") {
			return fmt.Errorf("%w: %s", ErrLocalWSCapacity, errText)
		}
		return fmt.Errorf("%w: %s", ErrLocalTransport, errText)
	}
	if strings.HasPrefix(errText, LocalStatePrefix) {
		return fmt.Errorf("%w: %s", ErrLocalTransport, errText)
	}
	return errors.New(errText)
}

func classifyWSBridgeError(errText string) error {
	if strings.HasPrefix(errText, LocalCapacityPrefix) {
		return fmt.Errorf("%w: %s", ErrLocalWSCapacity, errText)
	}
	return classifyBridgeError(errText)
}

func collectSpecHeaders(m map[string]string, pairs [][2]string, owned func(lower string) bool) [][2]string {
	out := make([][2]string, 0, len(m)+len(pairs))
	for _, kv := range pairs {
		lower := strings.ToLower(strings.TrimSpace(kv[0]))
		if lower != "" && !owned(lower) {
			out = append(out, [2]string{lower, kv[1]})
		}
	}
	for k, v := range m {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower != "" && !owned(lower) {
			out = append(out, [2]string{lower, v})
		}
	}
	return out
}

func headerPairsFromHTTP(h http.Header, owned func(lower string) bool) [][2]string {
	if len(h) == 0 {
		return nil
	}
	out := make([][2]string, 0, len(h))
	for name, vals := range h {
		lower := strings.ToLower(name)
		if owned(lower) {
			continue
		}
		for _, v := range vals {
			out = append(out, [2]string{lower, v})
		}
	}
	return out
}

func lookupPairCI(pairs [][2]string, targetLower string) string {
	for _, kv := range pairs {
		if strings.EqualFold(strings.TrimSpace(kv[0]), targetLower) {
			return kv[1]
		}
	}
	return ""
}

func httpOwned(lower string) bool {
	return lower == "content-length" || lower == "transfer-encoding"
}

func wsOwned(lower string) bool {
	switch lower {
	case "host", "connection", "upgrade", "content-length", "transfer-encoding":
		return true
	}
	return strings.HasPrefix(lower, "sec-websocket-")
}

func isInternalSub2APIHeader(lower string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(lower)), "x-sub2api-")
}

func restoreHeaders(pairs [][2]string) http.Header {
	h := make(http.Header, len(pairs))
	for _, kv := range pairs {
		h.Add(kv[0], kv[1])
	}
	return h
}
