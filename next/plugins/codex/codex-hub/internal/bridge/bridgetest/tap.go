package bridgetest

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/coder/websocket"
)

// obsContext mirrors ObsCtx of next/codex-cli (x-sub2api-codex-obs-ctx).
type obsContext struct {
	AccountID       int64  `json:"account_id"`
	ProxyFP         string `json:"proxy_fp"`
	ThreadID        string `json:"thread_id"`
	LogicalThreadID string `json:"logical_thread_id"`
	TurnID          string `json:"turn_id"`
	RequestKind     string `json:"request_kind"`
	WSPendingKey    string `json:"ws_pending_key"`
}

func (s requestSpec) obsContext() obsContext {
	var obs obsContext
	_ = json.Unmarshal([]byte(s.header(obsCtxHeader)), &obs)
	if obs.AccountID <= 0 {
		obs.AccountID, _ = strconv.ParseInt(strings.TrimPrefix(s.CookieScope, "account:"), 10, 64)
	}
	if obs.ThreadID == "" {
		obs.ThreadID = s.header("thread-id")
	}
	return obs
}

func (o obsContext) event(kind, transport string, status int) map[string]any {
	ev := map[string]any{
		"kind": kind, "transport": transport, "status": status,
		"account_id": o.AccountID, "proxy_fp": o.ProxyFP,
	}
	setIfPresent(ev, "thread_id", o.ThreadID)
	setIfPresent(ev, "logical_thread_id", o.LogicalThreadID)
	setIfPresent(ev, "turn_id", o.TurnID)
	setIfPresent(ev, "request_kind", o.RequestKind)
	if transport == "ws" {
		setIfPresent(ev, "ws_pending_key", o.WSPendingKey)
	}
	return ev
}

// emitHeaders reports the headers of an upstream answer.
func (h *Handler) emitHeaders(transport string, spec requestSpec, status int, header http.Header, wsConnID string) {
	ev := spec.obsContext().event("headers", transport, status)
	ev["url"] = spec.URL
	if cookies := header.Values("Set-Cookie"); len(cookies) > 0 {
		ev["set_cookies"] = cookies
	}
	setIfPresent(ev, "turn_state", header.Get("X-Codex-Turn-State"))
	setIfPresent(ev, "models_etag", modelsETag(spec.URL, header))
	setIfPresent(ev, "ws_conn_id", wsConnID)
	setRateLimits(ev, header)
	h.emit(ev)
}

// emitWSFailure ends the turn of a WebSocket dial that failed. A 426 refusal is not a failure: the caller falls
// back to HTTP within the same turn.
func (h *Handler) emitWSFailure(spec requestSpec, status int, header http.Header, code string) {
	obs := spec.obsContext()
	if status == http.StatusUpgradeRequired || obs.AccountID <= 0 {
		return
	}
	ev := obs.event("turn_done", "ws", status)
	ev["completed_status"] = "failed"
	setIfPresent(ev, "error_code", code)
	if status > 0 {
		ev["http_error_status"] = status
	}
	setRateLimits(ev, header)
	h.emit(ev)
}

func (h *Handler) emitWSClosed(spec requestSpec, wsConnID string) {
	if id := spec.obsContext().AccountID; id > 0 {
		h.emit(map[string]any{"kind": "ws_closed", "account_id": id, "ws_conn_id": wsConnID})
	}
}

func (h *Handler) emit(ev map[string]any) {
	if h.tap == nil {
		return
	}
	line, _ := json.Marshal(ev)
	h.tap(line)
}

func modelsETag(rawURL string, header http.Header) string {
	if etag := header.Get("X-Models-Etag"); etag != "" {
		return etag
	}
	if u, err := url.Parse(rawURL); err == nil && strings.HasSuffix(u.Path, "/codex/models") {
		return header.Get("Etag")
	}
	return ""
}

// setRateLimits copies the x-codex-* quota headers under their wire_tap names.
func setRateLimits(ev map[string]any, header http.Header) {
	limits := make(map[string]any)
	for _, window := range []string{"primary", "secondary"} {
		prefix := "x-codex-" + window + "-"
		if v, err := strconv.ParseFloat(header.Get(prefix+"used-percent"), 64); err == nil {
			limits[window+"_used_percent"] = v
		}
		if v, err := strconv.ParseInt(header.Get(prefix+"window-minutes"), 10, 64); err == nil {
			limits[window+"_window_minutes"] = v
		}
		if v, err := strconv.ParseInt(header.Get(prefix+"reset-at"), 10, 64); err == nil {
			limits[window+"_reset_at"] = v
		}
	}
	for _, name := range []string{"has-credits", "unlimited"} {
		if v, err := strconv.ParseBool(header.Get("x-codex-credits-" + name)); err == nil {
			limits["credits_"+strings.ReplaceAll(name, "-", "_")] = v
		}
	}
	setIfPresent(limits, "credits_balance", header.Get("x-codex-credits-balance"))
	setIfPresent(limits, "reached_type", header.Get("x-codex-rate-limit-reached-type"))
	if len(limits) > 0 {
		ev["rate_limits"] = limits
	}
}

func setIfPresent(ev map[string]any, key, value string) {
	if value != "" {
		ev[key] = value
	}
}

func asCloseError(err error) (websocket.CloseError, bool) {
	var ce websocket.CloseError
	ok := errors.As(err, &ce)
	return ce, ok
}
