package codexprim

import (
	"cmp"
	"net/url"
	"strings"

	"github.com/tidwall/gjson"
)

// NormalizeChatGPTBase canonicalizes a ChatGPT base URL (stripping trailing slashes
// and "/backend-api") and extracts its lowercase hostname.
func NormalizeChatGPTBase(raw string) (base, host string) {
	s := strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(raw), "/"), "/backend-api")
	if s == "" {
		s = "https://chatgpt.com"
	}
	if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
		return s, strings.ToLower(u.Hostname())
	}
	return s, "chatgpt.com"
}

// ObservedToolOutput records tool-call output outcome, duration, byte size, and content-item
// counts without retaining any raw tool output text.
type ObservedToolOutput struct {
	CallID     string `json:"call_id"`
	Failed     bool   `json:"failed,omitempty"`
	Success    bool   `json:"success"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	ByteLen    int    `json:"byte_len,omitempty"`
	TotalItems int    `json:"total_items,omitempty"`
	TextItems  int    `json:"text_items,omitempty"`
	ImageItems int    `json:"image_items,omitempty"`
	AudioItems int    `json:"audio_items,omitempty"`
}

// ExtractToolOutputs scans a Responses API JSON body's input field and extracts
// deduplicated tool-call output facts in appearance order.
func ExtractToolOutputs(rawBody []byte) []ObservedToolOutput {
	if len(rawBody) == 0 {
		return nil
	}
	in := gjson.GetBytes(rawBody, "input")
	if !in.Exists() {
		return nil
	}
	var out []ObservedToolOutput
	byCallIdx := make(map[string]int)
	appendItem := func(it gjson.Result) {
		if !it.IsObject() {
			return
		}
		rec, ok := ParseObservedToolOutput(it, strings.TrimSpace(it.Get("type").Str))
		if !ok {
			return
		}
		if idx, dup := byCallIdx[rec.CallID]; dup {
			out[idx] = rec
			return
		}
		byCallIdx[rec.CallID] = len(out)
		out = append(out, rec)
	}
	if in.IsObject() {
		appendItem(in)
	} else if in.IsArray() {
		for _, item := range in.Array() {
			appendItem(item)
		}
	}
	return out
}

// ParseObservedToolOutput inspects a single Responses input object item and returns
// its ObservedToolOutput if it is one of the 7 official tool output item types.
func ParseObservedToolOutput(it gjson.Result, rawTyp string) (ObservedToolOutput, bool) {
	if !it.IsObject() {
		return ObservedToolOutput{}, false
	}
	typ := strings.ToLower(strings.TrimSpace(rawTyp))
	switch typ {
	case "function_call_output", "custom_tool_call_output", "local_shell_call_output",
		"mcp_tool_call_output", "tool_search_output", "computer_call_output", "mcp_approval_response":
	default:
		return ObservedToolOutput{}, false
	}
	callID := strings.TrimSpace(cmp.Or(it.Get("call_id").Str, it.Get("approval_request_id").Str, it.Get("id").Str))
	if callID == "" {
		return ObservedToolOutput{}, false
	}
	success := evaluateToolOutputSuccess(it, typ)
	var durMs int64
	if d := it.Get("duration_ms"); d.Type == gjson.Number && d.Int() >= 0 {
		durMs = d.Int()
	}
	output := it.Get("output")
	if !output.Exists() {
		output = it.Get("content_items")
	}
	stats, objDurMs, innerFail := inspectToolOutputPayload(output)
	if durMs == 0 && objDurMs > 0 {
		durMs = objDurMs
	}
	if innerFail {
		success = false
	}
	stats.CallID = callID
	stats.Success = success
	stats.Failed = !success
	stats.DurationMs = durMs
	return stats, true
}

func evaluateToolOutputSuccess(it gjson.Result, typ string) bool {
	if it.Get("is_error").Bool() {
		return false
	}
	if ef := it.Get("error"); ef.Exists() && ef.Type != gjson.Null && strings.TrimSpace(ef.Raw) != `""` {
		return false
	}
	if st := strings.ToLower(strings.TrimSpace(it.Get("status").Str)); st == "failed" || st == "error" || st == "denied" {
		return false
	}
	if s := it.Get("success"); s.Exists() && s.Type != gjson.Null && !s.Bool() {
		return false
	}
	return typ != "mcp_approval_response" || !it.Get("approve").Exists() || it.Get("approve").Bool()
}

func inspectToolOutputPayload(output gjson.Result) (stats ObservedToolOutput, durMs int64, innerFail bool) {
	switch {
	case output.Type == gjson.String:
		stats.ByteLen, stats.TotalItems, stats.TextItems = len(output.Str), 1, 1
	case output.IsArray():
		stats.ByteLen = len(output.Raw)
		for _, elem := range output.Array() {
			countToolOutputElem(&stats, elem)
		}
	case output.IsObject():
		stats.ByteLen = len(output.Raw)
		if d := output.Get("duration_ms"); d.Type == gjson.Number && d.Int() >= 0 {
			durMs = d.Int()
		}
		if s := output.Get("success"); s.Exists() && s.Type != gjson.Null && !s.Bool() {
			innerFail = true
		}
		if output.Get("is_error").Bool() {
			innerFail = true
		}
		if content := output.Get("content"); content.IsArray() {
			for _, elem := range content.Array() {
				countToolOutputElem(&stats, elem)
			}
		} else {
			countToolOutputElem(&stats, output)
		}
	}
	return stats, durMs, innerFail
}

func countToolOutputElem(stats *ObservedToolOutput, elem gjson.Result) {
	stats.TotalItems++
	if !elem.IsObject() {
		stats.TextItems++
		return
	}
	et := strings.ToLower(strings.TrimSpace(elem.Get("type").Str))
	switch {
	case strings.Contains(et, "image"):
		stats.ImageItems++
	case strings.Contains(et, "audio"):
		stats.AudioItems++
	default:
		stats.TextItems++
	}
}

// AssistantMessageHash computes the 32-char hex anchor of an assistant message item's trimmed text/refusal.
func AssistantMessageHash(rawItem []byte) (string, bool) {
	return AssistantContentHash(gjson.GetBytes(rawItem, "content"))
}

// AssistantContentHash computes the 32-char hex anchor of a parsed assistant content gjson.Result.
func AssistantContentHash(content gjson.Result) (string, bool) {
	if !content.Exists() {
		return "", false
	}
	var sb strings.Builder
	switch {
	case content.Type == gjson.String:
		sb.WriteString(content.Str)
	case content.IsArray():
		for _, part := range content.Array() {
			if t := part.Get("text"); t.Type == gjson.String {
				sb.WriteString(t.Str)
			} else if r := part.Get("refusal"); r.Type == gjson.String {
				sb.WriteString(r.Str)
			}
		}
	default:
		return "", false
	}
	trimmed := strings.TrimSpace(sb.String())
	if trimmed == "" {
		return "", false
	}
	return ShortSHA256Hex(trimmed, 16), true
}
