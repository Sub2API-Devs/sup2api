package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Capture is what one capture run writes: every connection a client made
// to the capture proxy, as structured features. It holds no token, cookie
// value, key or salted identifier: those are kept as a shape only.
type Capture struct {
	Tool   string `json:"tool"`
	Format int    `json:"format"`
	Label  string `json:"label,omitempty"`
	Client string `json:"client,omitempty"`
	Notes  string `json:"notes,omitempty"`
	// TLSOrderRandom lists the JA4 of TLS stacks seen sending their
	// extensions in a different order per connection (rustls 0.23 does,
	// from a per-hello seed): for those only the extension set is compared.
	// Written by "fpcapture annotate" over a set of captures.
	TLSOrderRandom []string `json:"tls_extension_order_random,omitempty"`
	Connections    []*Conn  `json:"connections"`
}

const captureFormat = 1

// Conn is one client connection: how it reached the proxy (direct, through
// HTTP CONNECT or SOCKS5), its ClientHello, the HTTP exchanges on it and
// how it ended.
type Conn struct {
	Seq    int            `json:"seq"`
	Via    string         `json:"via"` // direct | connect | socks5
	Proxy  *ProxyHS       `json:"proxy,omitempty"`
	TLS    *ClientHello   `json:"tls,omitempty"`
	TLSNeg *TLSNegotiated `json:"tls_negotiated,omitempty"`
	// Plain is true for a connection that sent HTTP without TLS.
	Plain     bool        `json:"plain,omitempty"`
	Exchanges []*Exchange `json:"exchanges"`
	End       *ConnEnd    `json:"end,omitempty"`
	Error     string      `json:"error,omitempty"`
}

// TLSNegotiated is what the capture's TLS server agreed with the client.
type TLSNegotiated struct {
	Version     string `json:"version"`
	CipherSuite string `json:"cipher_suite"`
	ALPN        string `json:"alpn,omitempty"`
	Resumed     bool   `json:"resumed,omitempty"`
}

// ProxyHS is the proxy handshake the client sent before TLS.
type ProxyHS struct {
	Kind string `json:"kind"` // connect | socks5
	// Lines are the CONNECT request lines as sent (Proxy-Authorization
	// redacted to its scheme).
	Lines []string `json:"lines,omitempty"`
	// SOCKS5: offered methods, chosen method, command, address type, host.
	Methods []int  `json:"methods,omitempty"`
	Method  *int   `json:"method,omitempty"`
	Command int    `json:"command,omitempty"`
	ATYP    int    `json:"atyp,omitempty"`
	Target  string `json:"target"`
}

// ConnEnd says how the connection ended.
type ConnEnd struct {
	// FirstCloser is "client" when the client's side ended first, "proxy"
	// when the capture closed it (the upstream ended).
	FirstCloser string `json:"first_closer"`
	// CloseNotify is "yes" when the client's last TLS record was a
	// close_notify alert, "no" when it just closed the socket ("inferred" for
	// TLS 1.3, where alerts are encrypted: a lone 19-byte record).
	CloseNotify string `json:"close_notify,omitempty"`
	// TailRecords are the type/length of the client's last TLS records.
	TailRecords []string `json:"tail_records,omitempty"`
}

// Header is one header line as sent: the name in its wire case, the value
// unless it is secret or volatile, and the shape of the value.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
	Shape string `json:"shape,omitempty"`
}

// Exchange is one HTTP/1.1 request and its response, and the WebSocket
// session when the request was an upgrade.
type Exchange struct {
	Seq         int      `json:"seq"`
	RequestLine string   `json:"request_line"`
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	QueryKeys   []string `json:"query_keys,omitempty"`
	Headers     []Header `json:"headers"`
	HeadBytes   int      `json:"head_bytes"`

	ContentEncoding  string        `json:"content_encoding,omitempty"`
	TransferEncoding string        `json:"transfer_encoding,omitempty"`
	BodyLen          int           `json:"body_len"`
	DecodedLen       int           `json:"decoded_len,omitempty"`
	Zstd             *ZstdInfo     `json:"zstd,omitempty"`
	Body             *BodyFeatures `json:"body,omitempty"`

	Status      int        `json:"status"`
	RespHeaders []Header   `json:"response_headers,omitempty"`
	WS          *WSSession `json:"websocket,omitempty"`
}

// BodyFeatures are the comparable features of a JSON request body or
// WebSocket message.
type BodyFeatures struct {
	JSON bool   `json:"json"`
	Type string `json:"type,omitempty"`
	// Keys is the top-level key order.
	Keys []string `json:"keys,omitempty"`
	// ClientMetadataKeys is the key set of client_metadata (sorted: the
	// official client serialises a Rust HashMap, its order is random per
	// process); ClientMetadataOrder is the order as sent.
	ClientMetadataKeys  []string `json:"client_metadata_keys,omitempty"`
	ClientMetadataOrder []string `json:"client_metadata_order,omitempty"`
	// TurnMetadataKeys is the key order of the JSON in
	// client_metadata["x-codex-turn-metadata"].
	TurnMetadataKeys []string `json:"turn_metadata_keys,omitempty"`
	// Values holds stable scalar fields (stream, store, tool_choice, ...).
	Values     map[string]any `json:"values,omitempty"`
	InputItems int            `json:"input_items,omitempty"`
}

// stableFields are the body fields whose value is kept.
var stableFields = []string{"type", "stream", "store", "tool_choice", "parallel_tool_calls", "generate",
	"include", "service_tier", "mode", "prompt_cache_key"}

// presenceFields are kept as present/absent only.
var presenceFields = []string{"previous_response_id", "instructions", "reasoning", "text", "tools", "response_id"}

// secretHeaders never keep a value.
var secretHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "chatgpt-account-id": true,
	"cookie": true, "set-cookie": true, "x-oai-attestation": true,
}

// volatileHeaders keep only the shape of their value: keys, salted ids,
// lengths and timestamps differ on every run.
var volatileHeaders = map[string]bool{
	"sec-websocket-key": true, "sec-websocket-accept": true, "content-length": true,
	"x-client-request-id": true, "session-id": true, "session_id": true, "thread-id": true,
	"x-codex-window-id": true, "x-codex-installation-id": true, "x-codex-turn-state": true,
	"x-codex-parent-thread-id": true, "traceparent": true, "tracestate": true, "date": true,
	"x-request-id": true, "x-codex-turn-metadata": true, "openai-model": true,
}

var (
	uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-([0-9a-f])[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	hexRe  = regexp.MustCompile(`^[0-9a-f]+$`)
	b64Re  = regexp.MustCompile(`^[A-Za-z0-9+/_-]+=*$`)
	jwtRe  = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*$`)
)

// shapeOf describes a value without keeping it.
func shapeOf(v string) string {
	lv := strings.ToLower(v)
	switch {
	case v == "":
		return "empty"
	case uuidRe.MatchString(lv):
		return "uuid-v" + uuidRe.FindStringSubmatch(lv)[1]
	case strings.HasPrefix(v, "Bearer "):
		return "bearer:" + shapeOf(strings.TrimPrefix(v, "Bearer "))
	case strings.HasPrefix(v, "Basic "):
		return "basic"
	case jwtRe.MatchString(v):
		return "jwt"
	}
	if _, err := strconv.ParseInt(v, 10, 64); err == nil {
		return "int"
	}
	switch {
	case hexRe.MatchString(lv):
		return "hex" + strconv.Itoa(len(v))
	case strings.HasPrefix(v, "{"):
		return "json"
	case b64Re.MatchString(v):
		return "b64-" + strconv.Itoa(len(v))
	}
	return "str"
}

// headerOf turns a raw header line into a recorded header.
func headerOf(name, value string) Header {
	h := Header{Name: name}
	ln := strings.ToLower(name)
	switch {
	case ln == "cookie":
		h.Shape = "names=" + strings.Join(cookieNames(value, ";"), ";")
	case ln == "set-cookie":
		n, _, _ := strings.Cut(value, "=")
		h.Shape = "name=" + strings.TrimSpace(n)
	case ln == "proxy-authorization" || ln == "authorization":
		scheme, _, _ := strings.Cut(value, " ")
		h.Shape = scheme
		if ln == "authorization" {
			h.Shape = shapeOf(value)
		}
	case ln == "x-codex-turn-metadata":
		h.Shape = "json:" + strings.Join(jsonKeys([]byte(value)), ",")
	case secretHeaders[ln] || volatileHeaders[ln]:
		h.Shape = shapeOf(value)
	default:
		h.Value = value
	}
	return h
}

func cookieNames(v, sep string) []string {
	var out []string
	for _, part := range strings.Split(v, sep) {
		n, _, _ := strings.Cut(strings.TrimSpace(part), "=")
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

// jsonKeys returns the top-level keys of a JSON object in order; nil when
// it is not an object.
func jsonKeys(b []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var keys []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return keys
		}
		k, _ := t.(string)
		keys = append(keys, k)
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return keys
		}
	}
	return keys
}

// bodyFeatures extracts the comparable features of a JSON body.
func bodyFeatures(b []byte) *BodyFeatures {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return nil
	}
	f := &BodyFeatures{}
	var obj map[string]json.RawMessage
	if json.Unmarshal(b, &obj) != nil {
		return f
	}
	f.JSON = true
	f.Keys = jsonKeys(b)
	if t, ok := obj["type"]; ok {
		_ = json.Unmarshal(t, &f.Type)
	}
	f.Values = map[string]any{}
	for _, k := range stableFields {
		if raw, ok := obj[k]; ok {
			var v any
			_ = json.Unmarshal(raw, &v)
			if k == "prompt_cache_key" {
				v = shapeOf(strings.Trim(string(raw), `"`))
			}
			f.Values[k] = v
		}
	}
	for _, k := range presenceFields {
		if raw, ok := obj[k]; ok {
			f.Values[k+"?"] = string(raw) != "null"
		}
	}
	if len(f.Values) == 0 {
		f.Values = nil
	}
	var input []json.RawMessage
	if raw, ok := obj["input"]; ok && json.Unmarshal(raw, &input) == nil {
		f.InputItems = len(input)
	}
	if raw, ok := obj["client_metadata"]; ok {
		f.ClientMetadataOrder = jsonKeys(raw)
		f.ClientMetadataKeys = append([]string(nil), f.ClientMetadataOrder...)
		sort.Strings(f.ClientMetadataKeys)
		var cm map[string]any
		if json.Unmarshal(raw, &cm) == nil {
			if tm, ok := cm["x-codex-turn-metadata"].(string); ok {
				f.TurnMetadataKeys = jsonKeys([]byte(tm))
			}
		}
	}
	return f
}
