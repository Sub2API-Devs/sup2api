package telemetry

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
)

const (
	// ObsHeaderName is the loopback HTTP / WebSocket handshake correlation header
	// read and stripped by sub2api-codex-cli before any upstream egress.
	ObsHeaderName = "x-sub2api-codex-obs-ctx"

	// WSObsMetaKey is the per-frame correlation key inside WebSocket response.create
	// client_metadata, stripped in-place by sub2api-codex-cli ws_relay.rs.
	WSObsMetaKey = "__sub2api_obs_ctx"

	ObsKindHeaders  = "headers"
	ObsKindTurnDone = "turn_done"
)

// ObsContext carries correlation identifiers from the Go codex plugin to the
// local sub2api-codex-cli transport helper so its stdout NDJSON wire tap can
// tag response headers and completed streams with the exact account and turn.
type ObsContext struct {
	AccountID       int64  `json:"account_id,omitempty"`
	ProxyFP         string `json:"proxy_fp,omitempty"`
	ThreadID        string `json:"thread_id,omitempty"`
	LogicalThreadID string `json:"logical_thread_id,omitempty"`
	TurnID          string `json:"turn_id,omitempty"`
	RequestKind     string `json:"request_kind,omitempty"`
}

// Encode serializes ObsContext into a compact single-line JSON string.
func (c ObsContext) Encode() string {
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return string(b)
}

// ParseObsContext decodes a serialized ObsContext string.
func ParseObsContext(raw string) (ObsContext, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ObsContext{}, false
	}
	var out ObsContext
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return ObsContext{}, false
	}
	return out, true
}

// BridgeWireObservation matches one NDJSON line emitted on stdout by sub2api-codex-cli.
type BridgeWireObservation struct {
	Kind            string   `json:"kind"` // "headers" | "turn_done"
	Transport       string   `json:"transport,omitempty"`
	URL             string   `json:"url,omitempty"`
	Status          int      `json:"status,omitempty"`
	AccountID       int64    `json:"account_id,omitempty"`
	ProxyFP         string   `json:"proxy_fp,omitempty"`
	ThreadID        string   `json:"thread_id,omitempty"`
	LogicalThreadID string   `json:"logical_thread_id,omitempty"`
	TurnID          string   `json:"turn_id,omitempty"`
	RequestKind     string   `json:"request_kind,omitempty"`
	SetCookies      []string `json:"set_cookies,omitempty"`
	TurnState       string   `json:"turn_state,omitempty"`
	ModelsETag      string   `json:"models_etag,omitempty"`

	// Turn-completion ("kind": "turn_done") fields:
	ResponseID          string                  `json:"response_id,omitempty"`
	CompletedStatus     string                  `json:"completed_status,omitempty"`
	ErrorCode           string                  `json:"error_code,omitempty"`
	HTTPErrorStatus     *int                    `json:"http_error_status,omitempty"`
	TTFTMs              *int64                  `json:"ttft_ms,omitempty"`
	DurationMs          *int64                  `json:"duration_ms,omitempty"`
	ConnectMs           *int64                  `json:"connect_ms,omitempty"`
	WSTiming            *WSTimingObservation    `json:"ws_timing,omitempty"`
	Usage               *UsageObservation       `json:"usage,omitempty"`
	Tools               *ToolsObservation       `json:"tools,omitempty"`
	HasPendingToolCalls bool                    `json:"has_pending_tool_calls,omitempty"`
	CompactionCompleted bool                    `json:"compaction_completed,omitempty"`
	WebSearchIDs        []string                `json:"web_search_ids,omitempty"`
	ImageGenerationIDs  []string                `json:"image_generation_ids,omitempty"`
	ReasoningItems      []ReasoningObservedItem `json:"reasoning_items,omitempty"`
}

// IsWSUpgradeRequired reports whether the observation is a WebSocket handshake
// HTTP 426 Upgrade Required response (protocol negotiation asking the client
// to retry over HTTP, rather than an upstream request or routing failure).
func (o BridgeWireObservation) IsWSUpgradeRequired() bool {
	return o.Kind == ObsKindHeaders &&
		strings.EqualFold(o.Transport, "ws") &&
		o.Status == http.StatusUpgradeRequired
}

// IsUpstreamFailure reports whether the observation indicates an HTTP error
// (e.g. 529, 5xx, 429, 4xx, transport 0) or a failed stream completion.
// Note that HTTP 101 Switching Protocols and HTTP 426 Upgrade Required on
// WebSocket handshakes are not treated as upstream failures.
func (o BridgeWireObservation) IsUpstreamFailure() bool {
	if o.Status == 0 {
		if o.Kind == ObsKindHeaders {
			return true
		}
	} else if o.Status != http.StatusSwitchingProtocols && !o.IsWSUpgradeRequired() && (o.Status < 200 || o.Status >= 300) {
		return true
	}
	if o.HTTPErrorStatus != nil && *o.HTTPErrorStatus >= 400 {
		return true
	}
	if o.Kind == ObsKindTurnDone {
		if strings.EqualFold(o.CompletedStatus, "failed") || strings.TrimSpace(o.ErrorCode) != "" {
			return true
		}
	}
	return false
}

// WSTimingObservation captures server-reported responsesapi.websocket_timing durations.
type WSTimingObservation struct {
	OverheadMs          *float64 `json:"overhead_ms,omitempty"`
	InferenceMs         *float64 `json:"inference_ms,omitempty"`
	EngineIAPITTFTMs    *float64 `json:"engine_iapi_ttft_ms,omitempty"`
	EngineServiceTTFTMs *float64 `json:"engine_service_ttft_ms,omitempty"`
	EngineIAPITBTMs     *float64 `json:"engine_iapi_tbt_ms,omitempty"`
	EngineServiceTBTMs  *float64 `json:"engine_service_tbt_ms,omitempty"`
}

// UsageObservation captures token usage reported at turn completion.
type UsageObservation struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
	TotalTokens           int64 `json:"total_tokens"`
}

// ToolsObservation captures tool invocation counts and safe boolean flags from a turn.
type ToolsObservation struct {
	Total                     int  `json:"total"`
	ShellCommand              int  `json:"shell_command"`
	FileChange                int  `json:"file_change"`
	MCPTool                   int  `json:"mcp_tool"`
	DynamicTool               int  `json:"dynamic_tool"`
	SubagentTool              int  `json:"subagent_tool"`
	WebSearch                 int  `json:"web_search"`
	ImageGeneration           int  `json:"image_generation"`
	WebSearchQueryPresent     bool `json:"web_search_query_present"`
	ImageRevisedPromptPresent bool `json:"image_revised_prompt_present"`
}

const (
	ReasoningAnchorMsgHash         = "msg_hash"
	ReasoningAnchorCallDirect      = "call_direct"
	ReasoningAnchorCallPreFallback = "call_pre_msg_fallback"
)

// ReasoningObservedItem binds a sanitized reasoning item (containing encrypted_content)
// to either an assistant message hash or a tool call_id.
type ReasoningObservedItem struct {
	AnchorKind string `json:"anchor_kind"`
	Anchor     string `json:"anchor"`
	RawJSON    string `json:"raw_json"`
}

// UnmarshalJSON accepts raw_json encoded either as a JSON string or as an inline JSON object.
func (r *ReasoningObservedItem) UnmarshalJSON(data []byte) error {
	var wire struct {
		AnchorKind string          `json:"anchor_kind"`
		Anchor     string          `json:"anchor"`
		RawJSON    json.RawMessage `json:"raw_json"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	r.AnchorKind = strings.TrimSpace(wire.AnchorKind)
	r.Anchor = strings.TrimSpace(wire.Anchor)
	trimmed := bytes.TrimSpace(wire.RawJSON)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		r.RawJSON = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		r.RawJSON = strings.TrimSpace(s)
		return nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err == nil {
		r.RawJSON = compact.String()
	} else {
		r.RawJSON = string(trimmed)
	}
	return nil
}

// ParseBridgeWireObservation decodes a single NDJSON stdout line from sub2api-codex-cli,
// returning false for non-JSON lines (e.g. startup banner or plain log lines).
func ParseBridgeWireObservation(line []byte) (BridgeWireObservation, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return BridgeWireObservation{}, false
	}
	var obs BridgeWireObservation
	if err := json.Unmarshal(trimmed, &obs); err != nil {
		return BridgeWireObservation{}, false
	}
	if obs.Kind != ObsKindHeaders && obs.Kind != ObsKindTurnDone {
		return BridgeWireObservation{}, false
	}
	return obs, true
}
