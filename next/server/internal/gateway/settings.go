package gateway

import (
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

const (
	settingsKeyGateway = protocol.SettingsGateway
	settingsKeySticky  = protocol.SettingsSticky

	settingsTTL = 10 * time.Second

	// maxHookTimeout caps any hook call, including a manifest timeoutMs
	// (CONTRACTS §20.1). The admin default for hooks without timeoutMs has
	// its own, lower ceiling (maxDefaultHookTimeoutMs).
	maxHookTimeout = 30 * time.Second
)

// GatewaySettings is the "gateway" row of the settings table (CONTRACTS §8).
type GatewaySettings struct {
	MaxAttempts           int `json:"max_attempts"`
	PlatformCallTimeoutMs int `json:"platform_call_timeout_ms"`
	DefaultHookTimeoutMs  int `json:"default_hook_timeout_ms"`
	// PlatformHotpathTimeoutMs bounds the PlatformService calls that are part
	// of serving one gateway request rather than of a hook:
	// ResolveModel and EstimateUsage (before scheduling).
	//
	// It used to be default_hook_timeout_ms, which was wrong in both
	// directions: an administrator widening the hook default for one slow
	// hook also widened a hot-path RPC that has nothing to do with it, and
	// tightening the hook default tightened that RPC too. The two have no
	// reason to move together.
	PlatformHotpathTimeoutMs int `json:"platform_hotpath_timeout_ms"`
	// A request finding its account full queues for it
	// (docs/GATEWAY-CONCURRENCY-DESIGN.md §3). Sticky: its session's bound
	// account. Fallback: the least loaded candidate when all are full. 0 for
	// either number turns that queue off. The fallback queue is off by
	// default (user decision 2026-12-22): a request without a bound account
	// gets 429 at once when every candidate is full; only a bound sticky
	// request waits. Waiters are served first come first served across nodes;
	// a sticky request that finds the queue full or waits out
	// QueueStickyWaitSeconds gets 429, keeping its binding, whatever the
	// rule's on_failure.
	QueueStickyMaxWaiting   int `json:"queue_sticky_max_waiting"`
	QueueStickyWaitSeconds  int `json:"queue_sticky_wait_seconds"`
	QueueFallbackMaxWaiting int `json:"queue_fallback_max_waiting"`
	QueueFallbackWaitSecond int `json:"queue_fallback_wait_seconds"`
	// ClaudeMaxTokens is the built-in max_tokens override of the attempts
	// sent to Anthropic, off by default (claude_max_tokens.go). It replaces
	// claude_default_max_tokens, which a row may still hold and is ignored.
	ClaudeMaxTokens ClaudeMaxTokensRule `json:"claude_max_tokens"`
	// MediaDownloadMaxMB caps one media file the core downloads to inline it
	// into a request converted to Gemini (CONVERT-MATRIX §9.2).
	MediaDownloadMaxMB int `json:"media_download_max_mb"`
	// MaxRequestBodyMB is the one limit on a client request: the body of an
	// HTTP request and one WebSocket message. No endpoint, group or process
	// environment variable sets another, and it bounds nothing between the
	// core and a plugin (MaxRequestBodyBytes).
	MaxRequestBodyMB int `json:"max_request_body_mb"`
	// MaxInflightBodyMB bounds the client request bodies the node holds at
	// once, all requests together (body_budget.go); 0, the default, is no
	// limit.
	MaxInflightBodyMB int `json:"max_inflight_body_mb"`
	// PluginAnswerIdleTimeoutMs is how long a plugin that writes the answer
	// (ExecuteStream) may send no frame while the core waits for its next
	// one; ConverterCallTimeoutMs bounds one call of a plugin's converter:
	// ParseRequest and BuildRequest as a whole, a reply's stream each time
	// the core waits for the plugin (convert/limit.go). 0, the default, is
	// no limit:
	// nothing times a plugin's own work unless the administrator says so
	// (CONTRACTS §112.16).
	PluginAnswerIdleTimeoutMs int `json:"plugin_answer_idle_timeout_ms"`
	ConverterCallTimeoutMs    int `json:"converter_call_timeout_ms"`
}

func defaultGatewaySettings() GatewaySettings {
	return GatewaySettings{MaxAttempts: 3, PlatformCallTimeoutMs: 2000, DefaultHookTimeoutMs: 300,
		PlatformHotpathTimeoutMs: 300, QueueStickyMaxWaiting: 8, QueueStickyWaitSeconds: 120,
		QueueFallbackMaxWaiting: 0, QueueFallbackWaitSecond: 0, MediaDownloadMaxMB: 64,
		MaxRequestBodyMB: 256}
}

// Accepted ranges of the gateway settings (CONTRACTS §14.4).
const (
	minMaxAttempts           = 1
	maxMaxAttempts           = 10
	minPlatformCallTimeoutMs = 100
	maxPlatformCallTimeoutMs = 30000
	minDefaultHookTimeoutMs  = 50
	maxDefaultHookTimeoutMs  = 2000
	// The hot-path RPCs share the hook default's range: one of them delays
	// every request to its endpoint, the other holds a usage record open, and
	// neither is a place to wait seconds.
	minPlatformHotpathTimeoutMs = 50
	maxPlatformHotpathTimeoutMs = 2000
	maxQueueWaiting             = 10000
	maxQueueWaitSeconds         = 600
	minMediaDownloadMaxMB       = 1
	maxMediaDownloadMaxMB       = 1024
	minMaxRequestBodyMB         = 1
	maxMaxRequestBodyMB         = 1024
	maxMaxInflightBodyMB        = 65536
	// The two plugin time limits: 0 (none), else within this range.
	minPluginTimeLimitMs = 1000
	maxPluginTimeLimitMs = 3600000
	// claude_max_tokens: the fallback key, its suggested value, and the caps
	// on the models (one override operation each), a name and a value.
	claudeDefaultKey         = "default"
	defaultClaudeMaxTokens   = 8192
	maxClaudeMaxTokensModels = core.MaxParamOverrideOperations
	maxClaudeMaxTokensName   = 200
	maxClaudeMaxTokens       = 1 << 20
)

// normalized fills unset (<= 0) fields with the defaults and clamps the
// others into the accepted ranges, so a stored row written before the
// validation existed still yields usable values.
func (s GatewaySettings) normalized() GatewaySettings {
	d := defaultGatewaySettings()
	clamp := func(v, def, lo, hi int) int {
		switch {
		case v <= 0:
			return def
		case v < lo:
			return lo
		case v > hi:
			return hi
		}
		return v
	}
	s.MaxAttempts = clamp(s.MaxAttempts, d.MaxAttempts, minMaxAttempts, maxMaxAttempts)
	s.PlatformCallTimeoutMs = clamp(s.PlatformCallTimeoutMs, d.PlatformCallTimeoutMs, minPlatformCallTimeoutMs, maxPlatformCallTimeoutMs)
	s.DefaultHookTimeoutMs = clamp(s.DefaultHookTimeoutMs, d.DefaultHookTimeoutMs, minDefaultHookTimeoutMs, maxDefaultHookTimeoutMs)
	s.PlatformHotpathTimeoutMs = clamp(s.PlatformHotpathTimeoutMs, d.PlatformHotpathTimeoutMs,
		minPlatformHotpathTimeoutMs, maxPlatformHotpathTimeoutMs)
	// Unlike the fields above, 0 means something here (off): a row written
	// before these fields existed reads them as their defaults because the
	// row is decoded over defaultGatewaySettings.
	bound := func(v, hi int) int { return min(max(v, 0), hi) }
	s.QueueStickyMaxWaiting = bound(s.QueueStickyMaxWaiting, maxQueueWaiting)
	s.QueueStickyWaitSeconds = bound(s.QueueStickyWaitSeconds, maxQueueWaitSeconds)
	s.QueueFallbackMaxWaiting = bound(s.QueueFallbackMaxWaiting, maxQueueWaiting)
	s.QueueFallbackWaitSecond = bound(s.QueueFallbackWaitSecond, maxQueueWaitSeconds)
	s.MediaDownloadMaxMB = clamp(s.MediaDownloadMaxMB, d.MediaDownloadMaxMB, minMediaDownloadMaxMB, maxMediaDownloadMaxMB)
	s.MaxRequestBodyMB = clamp(s.MaxRequestBodyMB, d.MaxRequestBodyMB, minMaxRequestBodyMB, maxMaxRequestBodyMB)
	s.MaxInflightBodyMB = bound(s.MaxInflightBodyMB, maxMaxInflightBodyMB)
	s.ClaudeMaxTokens = s.ClaudeMaxTokens.normalized()
	limit := func(v int) int {
		if v <= 0 {
			return 0
		}
		return min(max(v, minPluginTimeLimitMs), maxPluginTimeLimitMs)
	}
	s.PluginAnswerIdleTimeoutMs = limit(s.PluginAnswerIdleTimeoutMs)
	s.ConverterCallTimeoutMs = limit(s.ConverterCallTimeoutMs)
	return s
}

// pluginAnswerIdle is how long a plugin writing an answer may stay silent
// while the core waits for its next frame; 0 is no limit.
func (s GatewaySettings) pluginAnswerIdle() time.Duration {
	return time.Duration(s.PluginAnswerIdleTimeoutMs) * time.Millisecond
}

// ConverterCallTimeout bounds one call of a plugin's converter; 0 is no
// limit.
func (s GatewaySettings) ConverterCallTimeout() time.Duration {
	return time.Duration(s.ConverterCallTimeoutMs) * time.Millisecond
}

// mediaDownloadMaxBytes caps one media download (CONVERT-MATRIX §9.2).
func (s GatewaySettings) mediaDownloadMaxBytes() int64 {
	mb := s.MediaDownloadMaxMB
	if mb <= 0 {
		mb = defaultGatewaySettings().MediaDownloadMaxMB
	}
	return int64(mb) << 20
}

// MaxRequestBodyBytes is the request body limit in bytes: the largest client
// request body and WebSocket message the gateway reads. An unnormalised
// setting reads as the default.
func (s GatewaySettings) MaxRequestBodyBytes() int64 {
	mb := s.MaxRequestBodyMB
	if mb <= 0 {
		mb = defaultGatewaySettings().MaxRequestBodyMB
	}
	return int64(mb) << 20
}

// maxInflightBodyBytes is the in-flight request body budget in bytes; 0 is
// no limit.
func (s GatewaySettings) maxInflightBodyBytes() int64 {
	return int64(max(s.MaxInflightBodyMB, 0)) << 20
}

// platformTimeout bounds one PlatformService.ClassifyError call (an upstream
// failure of a relay that did not wait) and the lookup of the client
// disconnect policy. It does not time Execute: nothing does.
func (s GatewaySettings) platformTimeout() time.Duration {
	return time.Duration(s.PlatformCallTimeoutMs) * time.Millisecond
}

// hotpathTimeout bounds one PlatformService.ResolveModel or
// PlatformService.EstimateUsage call: the RPCs before scheduling that belong
// to serving one gateway request but are not hooks. A zero or unnormalised setting falls back
// to the default instead of "no deadline".
func (s GatewaySettings) hotpathTimeout() time.Duration {
	ms := s.PlatformHotpathTimeoutMs
	if ms <= 0 {
		ms = defaultGatewaySettings().PlatformHotpathTimeoutMs
	}
	return time.Duration(ms) * time.Millisecond
}

func (s GatewaySettings) queueStickyWait() time.Duration {
	return time.Duration(s.QueueStickyWaitSeconds) * time.Second
}

func (s GatewaySettings) queueFallbackWait() time.Duration {
	return time.Duration(s.QueueFallbackWaitSecond) * time.Second
}

// queueing says whether a request may queue for an account at all.
func (s GatewaySettings) queueing() bool {
	return (s.QueueStickyMaxWaiting > 0 && s.QueueStickyWaitSeconds > 0) ||
		(s.QueueFallbackMaxWaiting > 0 && s.QueueFallbackWaitSecond > 0)
}
