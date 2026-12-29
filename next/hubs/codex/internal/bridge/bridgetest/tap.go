package bridgetest

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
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

func obsContextOf(call subhubtest.Call) obsContext {
	var obs obsContext
	_ = json.Unmarshal([]byte(call.Header(obsCtxHeader)), &obs)
	if obs.AccountID <= 0 {
		obs.AccountID, _ = strconv.ParseInt(strings.TrimPrefix(call.CookieScope, "account:"), 10, 64)
	}
	if obs.ThreadID == "" {
		obs.ThreadID = call.Header("thread-id")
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

// wireTapLine turns a bridge event into the wire_tap line of the Rust helper, or nil when it prints none.
func wireTapLine(ev subhubtest.Event) map[string]any {
	switch ev.Kind {
	case subhubtest.EventHeaders:
		return headersLine(ev)
	case subhubtest.EventWSFailed:
		return wsFailureLine(ev)
	case subhubtest.EventWSClosed:
		if id := obsContextOf(ev.Call).AccountID; id > 0 {
			return map[string]any{"kind": "ws_closed", "account_id": id, "ws_conn_id": ev.WSConnID}
		}
	}
	return nil
}

// headersLine reports the headers of an upstream answer.
func headersLine(ev subhubtest.Event) map[string]any {
	line := obsContextOf(ev.Call).event("headers", ev.Transport, ev.Status)
	line["url"] = ev.Call.URL
	if cookies := ev.Header.Values("Set-Cookie"); len(cookies) > 0 {
		line["set_cookies"] = cookies
	}
	setIfPresent(line, "turn_state", ev.Header.Get("X-Codex-Turn-State"))
	setIfPresent(line, "models_etag", modelsETag(ev.Call.URL, ev.Header))
	setIfPresent(line, "ws_conn_id", ev.WSConnID)
	setRateLimits(line, ev.Header)
	return line
}

// wsFailureLine ends the turn of a WebSocket dial that failed. A 426 refusal is not a failure: the caller falls
// back to HTTP within the same turn.
func wsFailureLine(ev subhubtest.Event) map[string]any {
	obs := obsContextOf(ev.Call)
	if ev.Status == http.StatusUpgradeRequired || obs.AccountID <= 0 {
		return nil
	}
	line := obs.event("turn_done", "ws", ev.Status)
	line["completed_status"] = "failed"
	setIfPresent(line, "error_code", ev.ErrorCode)
	if ev.Status > 0 {
		line["http_error_status"] = ev.Status
	}
	setRateLimits(line, ev.Header)
	return line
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
