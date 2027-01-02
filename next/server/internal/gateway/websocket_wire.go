package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

const wsFieldRateLimitShield = "codex_hub_rate_limit_shield"

func stripWSInternalFields(data []byte) []byte {
	if !bytes.Contains(data, []byte(wsFieldRateLimitShield)) || !gjson.ValidBytes(data) {
		return data
	}
	out := slices.Clone(data)
	for _, path := range []string{
		wsFieldRateLimitShield,
		"error." + wsFieldRateLimitShield,
		"response.error." + wsFieldRateLimitShield,
	} {
		if gjson.GetBytes(out, path).Exists() {
			if next, err := sjson.DeleteBytes(out, path); err == nil {
				out = next
			}
		}
	}
	return out
}

func hasWSRateLimitShield(data []byte) bool {
	if !bytes.Contains(data, []byte(wsFieldRateLimitShield)) || !gjson.ValidBytes(data) {
		return false
	}
	for _, path := range []string{
		wsFieldRateLimitShield,
		"error." + wsFieldRateLimitShield,
		"response.error." + wsFieldRateLimitShield,
	} {
		if strings.TrimSpace(gjson.GetBytes(data, path).String()) != "" {
			return true
		}
	}
	return false
}

func isWSRateLimitCode(s string) bool {
	switch s {
	case "rate_limit_error", "rate_limit_exceeded", "usage_limit_reached",
		"insufficient_quota", "spend_limit_reached", "credit_balance_exhausted",
		"usage_not_included", "too_many_requests",
		"organization_usage_limit_exceeded", "api_key_spend_limit_exceeded",
		"project_spend_limit_exceeded", "organization_spend_limit_exceeded":
		return true
	}
	return strings.Contains(s, "rate_limit") || strings.Contains(s, "usage_limit")
}

func extractWSErrorStatusInt(data []byte, paths ...string) int {
	for _, path := range paths {
		if st := int(gjson.GetBytes(data, path).Int()); st > 0 {
			return st
		}
	}
	return 0
}

func responseFailedClassifyStatus(data []byte) (int, bool) {
	errObj := gjson.GetBytes(data, "response.error")
	if !errObj.IsObject() {
		errObj = gjson.GetBytes(data, "error")
	}
	st := extractWSErrorStatusInt(data,
		"response.error.status",
		"response.error.status_code",
		"error.status",
		"error.status_code",
		"status",
		"status_code",
	)
	hasShield := hasWSRateLimitShield(data)
	if !errObj.IsObject() && !hasShield && st < 400 {
		return 0, false
	}
	code := strings.ToLower(strings.TrimSpace(errObj.Get("code").String()))
	typ := strings.ToLower(strings.TrimSpace(errObj.Get("type").String()))
	if hasShield || isWSRateLimitCode(code) || isWSRateLimitCode(typ) {
		if st < 400 {
			st = http.StatusTooManyRequests
		}
		return st, true
	}
	if st < 400 {
		st = http.StatusBadGateway
	}
	return st, true
}

func errorEventClassifyStatus(data []byte) int {
	st := extractWSErrorStatusInt(data,
		"status",
		"status_code",
		"error.status",
		"error.status_code",
		"response.error.status",
		"response.error.status_code",
	)
	if st >= 400 {
		return st
	}
	errObj := gjson.GetBytes(data, "error")
	if !errObj.IsObject() {
		errObj = gjson.GetBytes(data, "response.error")
	}
	code := strings.ToLower(strings.TrimSpace(errObj.Get("code").String()))
	typ := strings.ToLower(strings.TrimSpace(errObj.Get("type").String()))
	if hasWSRateLimitShield(data) || isWSRateLimitCode(code) || isWSRateLimitCode(typ) {
		return http.StatusTooManyRequests
	}
	return st
}

func (s *wsSession) write(ctx context.Context, typ websocket.MessageType, data []byte) error {
	if typ == websocket.MessageText {
		data = stripWSInternalFields(data)
	}
	return s.client.Write(ctx, typ, data)
}

// sendError tells the client that a turn could not run, in the Responses
// error event shape; the connection stays open.
func (s *wsSession) sendError(ctx context.Context, e *gwError) {
	status := e.Status
	if status <= 0 || status == statusClientClosed {
		status = http.StatusInternalServerError
	}
	t := e.Type
	if t == "" {
		t = openaiType(status)
	}
	code := e.Code
	if code == "" {
		code = defaultCode(status)
	}
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(status)
	}
	body, _ := json.Marshal(map[string]any{"type": "error", "status": status,
		"error": map[string]any{"type": t, "code": code, "message": msg, "param": nil}})
	_ = s.write(ctx, websocket.MessageText, body)
}

// wsMessageError answers why a client message cannot start a turn: it is not
// a JSON object within the shape limits, or not a response.create.
func wsMessageError(data []byte) *gwError {
	shape := scanJSONShape(data)
	if shape.tooDeep {
		return jsonShapeError(shape, "message")
	}
	if !utf8.Valid(data) || !gjson.ValidBytes(data) || !gjson.ParseBytes(data).IsObject() {
		return &gwError{Status: http.StatusBadRequest, Code: core.ErrInvalidArgument.Code, Message: "message is not a JSON object"}
	}
	if e := jsonShapeError(shape, "message"); e != nil {
		return e
	}
	if typ := gjson.GetBytes(data, "type").String(); typ != "response.create" {
		return &gwError{Status: http.StatusBadRequest, Code: core.ErrInvalidArgument.Code,
			Message: "unsupported message type " + strconvQuote(typ) + ": only response.create is accepted"}
	}
	return nil
}

// errorEventHeaders reads the "headers", "error.headers", or "response.headers"
// object of an error or response.failed event as the error's response headers;
// nil when the event carries none. String and number values are kept, as their
// text.
func errorEventHeaders(data []byte) http.Header {
	var obj gjson.Result
	for _, path := range []string{"headers", "error.headers", "response.headers"} {
		if cand := gjson.GetBytes(data, path); cand.IsObject() {
			obj = cand
			break
		}
	}
	if !obj.IsObject() {
		return nil
	}
	h := http.Header{}
	obj.ForEach(func(k, v gjson.Result) bool {
		if v.Type == gjson.String || v.Type == gjson.Number {
			h.Set(k.String(), v.String())
		}
		return true
	})
	return h
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(truncateUTF8(s, 100))
	return string(bytes.TrimSpace(b))
}

// handshakeOwned reports the headers of a WebSocket handshake the transport
// writes (framing and the WebSocket handshake headers): a plugin's are left
// out.
func handshakeOwned(name string) bool {
	switch strings.ToLower(name) {
	case "content-length", "content-type", "accept-encoding", "connection", "transfer-encoding", "upgrade",
		"sec-websocket-key", "sec-websocket-version", "sec-websocket-extensions", "sec-websocket-accept":
		return true
	}
	return false
}
