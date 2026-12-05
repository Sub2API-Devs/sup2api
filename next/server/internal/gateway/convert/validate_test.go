package convert

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Rule validators of the four upstream request protocols: what a real
// upstream rejects with a 400 although the body is well-formed JSON (pairing
// of tool calls and results, role order, required members). The conformance
// tests (conformance_test.go) run every converted request through the
// validator of its target protocol, the way a fake upstream that knows the
// rules would. The validators are written from the providers' API
// references, independent of the builders they check.
//
// A validator returns one line per violation, "<rule>: <where and what>";
// the rule names are stable, known gaps refer to them.

// validateUpstream runs the validator of an upstream protocol.
func validateUpstream(protocol string, body []byte) []string {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return []string{"json: " + err.Error()}
	}
	v := &violations{}
	switch protocol {
	case "openai.chat":
		validateChat(v, req)
	case "openai.responses":
		validateResponses(v, req)
	case "anthropic.messages":
		validateAnthropic(v, req)
	case "gemini.generate", "gemini.stream_generate":
		validateGemini(v, req)
	case "anthropic.count_tokens":
		validateAnthropicCount(v, req)
	case "gemini.count_tokens":
		validateGeminiCount(v, req)
	case "openai.embeddings":
		validateOpenAIEmbeddings(v, req)
	case "gemini.batch_embed":
		validateGeminiBatchEmbed(v, req)
	default:
		v.addf("protocol", "no validator for %s", protocol)
	}
	return v.list
}

type violations struct{ list []string }

func (v *violations) addf(rule, format string, args ...any) {
	v.list = append(v.list, rule+": "+fmt.Sprintf(format, args...))
}

// Accessors over decoded JSON; a missing or mistyped member is the zero
// value.
func vObj(x any) map[string]any { m, _ := x.(map[string]any); return m }
func vArr(x any) []any          { a, _ := x.([]any); return a }
func vStr(x any) string         { s, _ := x.(string); return s }
func vNum(x any) (float64, bool) {
	n, ok := x.(float64)
	return n, ok
}

// vText is the text of a content that is a string or a list of parts with a
// "text" member.
func vText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	var sb strings.Builder
	for _, p := range vArr(content) {
		sb.WriteString(vStr(vObj(p)["text"]))
	}
	return sb.String()
}

func mentionsJSON(s string) bool { return strings.Contains(strings.ToLower(s), "json") }

// forbid reports members of another protocol in the body.
func forbid(v *violations, req map[string]any, names ...string) {
	for _, n := range names {
		if _, ok := req[n]; ok {
			v.addf("foreign_member", "%q is not a member of this protocol", n)
		}
	}
}

// ---- OpenAI chat completions ----

func validateChat(v *violations, req map[string]any) {
	forbid(v, req, "input", "instructions", "max_output_tokens", "system", "contents", "text", "stop_sequences", "generationConfig")
	if vStr(req["model"]) == "" {
		v.addf("model", "missing")
	}
	msgs := vArr(req["messages"])
	if len(msgs) == 0 {
		v.addf("messages", "empty")
	}
	if _, a := req["max_tokens"]; a {
		if _, b := req["max_completion_tokens"]; b {
			v.addf("max_tokens", "max_tokens and max_completion_tokens both set")
		}
	}
	seen := map[string]bool{} // every call id of the conversation
	var pending []string      // call ids of the latest assistant message still unanswered
	open := map[string]bool{} // ids the tool messages of the current run may answer
	text := strings.Builder{} // all message text, for the json_object rule
	for i, raw := range msgs {
		m := vObj(raw)
		role := vStr(m["role"])
		text.WriteString(vText(m["content"]))
		if role != "tool" && len(pending) > 0 {
			v.addf("chat_unanswered_call", "messages[%d]: tool_calls %v have no tool message before the next %s message", i, pending, role)
			pending = nil
		}
		switch role {
		case "system", "developer", "user":
			if _, ok := m["content"]; !ok {
				v.addf("content", "messages[%d]: %s message without content", i, role)
			}
			open = map[string]bool{}
		case "assistant":
			open = map[string]bool{}
			calls := vArr(m["tool_calls"])
			if _, has := m["tool_calls"]; has && len(calls) == 0 {
				v.addf("tool_calls", "messages[%d]: empty tool_calls", i)
			}
			if len(calls) == 0 && vText(m["content"]) == "" && vStr(m["refusal"]) == "" && m["function_call"] == nil {
				v.addf("content", "messages[%d]: assistant message with no content, refusal or tool_calls", i)
			}
			for j, rc := range calls {
				c := vObj(rc)
				id := vStr(c["id"])
				if id == "" {
					v.addf("call_id", "messages[%d].tool_calls[%d]: missing id", i, j)
				}
				if seen[id] {
					v.addf("call_id", "messages[%d].tool_calls[%d]: duplicate id %q", i, j, id)
				}
				if len(id) > 40 {
					v.addf("call_id_length", "messages[%d].tool_calls[%d]: id of %d characters, at most 40", i, j, len(id))
				}
				seen[id] = true
				open[id] = true
				pending = append(pending, id)
				switch vStr(c["type"]) {
				case "function":
					f := vObj(c["function"])
					if vStr(f["name"]) == "" {
						v.addf("call_name", "messages[%d].tool_calls[%d]: missing function.name", i, j)
					}
					args, ok := f["arguments"].(string)
					if !ok || !json.Valid([]byte(args)) {
						v.addf("call_args", "messages[%d].tool_calls[%d]: arguments are not a JSON string", i, j)
					}
				case "custom":
					if vStr(vObj(c["custom"])["name"]) == "" {
						v.addf("call_name", "messages[%d].tool_calls[%d]: missing custom.name", i, j)
					}
				default:
					v.addf("call_type", "messages[%d].tool_calls[%d]: type %q", i, j, vStr(c["type"]))
				}
			}
		case "tool":
			id := vStr(m["tool_call_id"])
			if !open[id] {
				v.addf("chat_orphan_result", "messages[%d]: tool message %q does not answer a tool_call of the preceding assistant message", i, id)
			}
			if _, ok := m["content"]; !ok {
				v.addf("content", "messages[%d]: tool message without content", i)
			}
			pending = slices.DeleteFunc(pending, func(p string) bool { return p == id })
		case "function":
		default:
			v.addf("role", "messages[%d]: role %q", i, role)
		}
	}
	if len(pending) > 0 {
		v.addf("chat_unanswered_call", "tool_calls %v have no tool message at the end of the conversation", pending)
	}

	names := map[string]bool{}
	for i, rt := range vArr(req["tools"]) {
		t := vObj(rt)
		var name string
		switch vStr(t["type"]) {
		case "function":
			name = vStr(vObj(t["function"])["name"])
		case "custom":
			name = vStr(vObj(t["custom"])["name"])
		default:
			v.addf("tool_type", "tools[%d]: type %q", i, vStr(t["type"]))
			continue
		}
		if !vOpenAIName.MatchString(name) {
			v.addf("tool_name", "tools[%d]: name %q", i, name)
		}
		if names[name] {
			v.addf("tool_name", "tools[%d]: duplicate name %q", i, name)
		}
		names[name] = true
	}
	if _, has := req["tools"]; has && len(names) == 0 {
		v.addf("tools", "empty tools")
	}
	switch tc := req["tool_choice"].(type) {
	case nil:
	case string:
		if !slices.Contains([]string{"none", "auto", "required"}, tc) {
			v.addf("tool_choice", "%q", tc)
		}
		if tc == "required" && len(names) == 0 {
			v.addf("tool_choice", "required without tools")
		}
	case map[string]any:
		name := vStr(vObj(tc["function"])["name"]) + vStr(vObj(tc["custom"])["name"])
		if t := vStr(tc["type"]); (t == "function" || t == "custom") && !names[name] {
			v.addf("tool_choice", "names the undeclared tool %q", name)
		}
	default:
		v.addf("tool_choice", "neither a string nor an object")
	}
	if _, has := req["parallel_tool_calls"]; has && len(names) == 0 {
		v.addf("parallel_tool_calls", "set without tools")
	}

	if rf := vObj(req["response_format"]); rf != nil {
		switch vStr(rf["type"]) {
		case "text":
		case "json_object":
			if !mentionsJSON(text.String()) {
				v.addf("json_word", "response_format json_object needs the word json in the messages")
			}
		case "json_schema":
			js := vObj(rf["json_schema"])
			if vStr(js["name"]) == "" || vObj(js["schema"]) == nil {
				v.addf("response_format", "json_schema without name or schema")
			}
		default:
			v.addf("response_format", "type %q", vStr(rf["type"]))
		}
	}
	validateStop(v, req["stop"], 4)
	if so, has := req["stream_options"]; has && req["stream"] != true && so != nil {
		v.addf("stream_options", "set without stream")
	}
}

var vOpenAIName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// validateStop checks a stop member that is a string or up to limit
// non-empty strings.
func validateStop(v *violations, stop any, limit int) {
	switch s := stop.(type) {
	case nil, string:
	case []any:
		if len(s) > limit {
			v.addf("stop", "%d sequences, at most %d", len(s), limit)
		}
		for _, x := range s {
			if vStr(x) == "" {
				v.addf("stop", "empty or non-string sequence")
			}
		}
	default:
		v.addf("stop", "neither a string nor a list")
	}
}

// ---- OpenAI responses ----

func validateResponses(v *violations, req map[string]any) {
	forbid(v, req, "messages", "max_tokens", "max_completion_tokens", "response_format", "stop", "system", "contents",
		"stop_sequences", "generationConfig", "stream_options", "n", "seed", "presence_penalty", "frequency_penalty")
	if vStr(req["model"]) == "" {
		v.addf("model", "missing")
	}
	if ins, ok := req["instructions"]; ok {
		if _, str := ins.(string); !str && ins != nil {
			v.addf("instructions", "not a string")
		}
	}
	var text strings.Builder
	calls := map[string]string{} // call id -> item type, in order of appearance
	answered := map[string]bool{}
	switch in := req["input"].(type) {
	case string:
		text.WriteString(in)
	case []any:
		if len(in) == 0 {
			v.addf("input", "empty")
		}
		for i, raw := range in {
			it := vObj(raw)
			typ := vStr(it["type"])
			if typ == "" && it["role"] != nil {
				typ = "message"
			}
			switch typ {
			case "message":
				role := vStr(it["role"])
				text.WriteString(vText(it["content"]))
				if !slices.Contains([]string{"user", "assistant", "system", "developer"}, role) {
					v.addf("role", "input[%d]: role %q", i, role)
				}
				for j, rp := range vArr(it["content"]) {
					pt := vStr(vObj(rp)["type"])
					out := pt == "output_text" || pt == "refusal"
					in := pt == "input_text" || pt == "input_image" || pt == "input_file" || pt == "input_audio"
					if !out && !in {
						v.addf("part_type", "input[%d].content[%d]: type %q", i, j, pt)
					} else if out != (role == "assistant") {
						v.addf("part_type", "input[%d].content[%d]: %s in a %s message", i, j, pt, role)
					}
				}
				if it["content"] == nil {
					v.addf("content", "input[%d]: message without content", i)
				}
			case "function_call", "custom_tool_call":
				id := vStr(it["call_id"])
				if id == "" || vStr(it["name"]) == "" {
					v.addf("call_id", "input[%d]: %s without call_id or name", i, typ)
				}
				if _, dup := calls[id]; dup {
					v.addf("call_id", "input[%d]: duplicate call_id %q", i, id)
				}
				if len(id) > 64 {
					v.addf("call_id_length", "input[%d]: call_id of %d characters, at most 64", i, len(id))
				}
				calls[id] = typ
				if typ == "function_call" {
					if args, ok := it["arguments"].(string); !ok || !json.Valid([]byte(args)) {
						v.addf("call_args", "input[%d]: arguments are not a JSON string", i)
					}
				} else if _, ok := it["input"].(string); !ok {
					v.addf("call_args", "input[%d]: custom_tool_call input is not a string", i)
				}
			case "function_call_output", "custom_tool_call_output":
				id := vStr(it["call_id"])
				if want := strings.TrimSuffix(typ, "_output"); calls[id] != want {
					v.addf("responses_orphan_output", "input[%d]: no %s with call_id %q before this %s", i, want, id, typ)
				}
				if answered[id] {
					v.addf("responses_orphan_output", "input[%d]: call_id %q answered twice", i, id)
				}
				answered[id] = true
				switch it["output"].(type) {
				case string, []any:
				default:
					v.addf("content", "input[%d]: output is neither a string nor a list", i)
				}
			case "reasoning", "item_reference", "web_search_call", "image_generation_call", "compaction":
			default:
				v.addf("item_type", "input[%d]: type %q", i, typ)
			}
		}
	default:
		v.addf("input", "neither a string nor a list")
	}
	for id, typ := range calls {
		if !answered[id] {
			v.addf("responses_unanswered_call", "%s %q has no output item", typ, id)
		}
	}
	slices.Sort(v.list)

	names := map[string]bool{}
	nTools := 0
	for i, rt := range vArr(req["tools"]) {
		t := vObj(rt)
		nTools++
		switch vStr(t["type"]) {
		case "function", "custom":
			name := vStr(t["name"])
			if !vOpenAIName.MatchString(name) {
				v.addf("tool_name", "tools[%d]: name %q", i, name)
			}
			if t["function"] != nil {
				v.addf("tool_type", "tools[%d]: chat-style nested function", i)
			}
			names[name] = true
		case "":
			v.addf("tool_type", "tools[%d]: no type", i)
		}
	}
	switch tc := req["tool_choice"].(type) {
	case nil:
	case string:
		if !slices.Contains([]string{"none", "auto", "required"}, tc) {
			v.addf("tool_choice", "%q", tc)
		}
		if tc == "required" && nTools == 0 {
			v.addf("tool_choice", "required without tools")
		}
	case map[string]any:
		if t := vStr(tc["type"]); (t == "function" || t == "custom") && !names[vStr(tc["name"])] {
			v.addf("tool_choice", "names the undeclared tool %q", vStr(tc["name"]))
		}
	default:
		v.addf("tool_choice", "neither a string nor an object")
	}
	if f := vObj(vObj(req["text"])["format"]); f != nil {
		switch vStr(f["type"]) {
		case "text":
		case "json_object":
			// The upstream looks for the word in the input messages, not in
			// instructions.
			if !mentionsJSON(text.String()) {
				v.addf("json_word", "text.format json_object needs the word json in the input messages")
			}
		case "json_schema":
			if vStr(f["name"]) == "" || vObj(f["schema"]) == nil {
				v.addf("response_format", "json_schema without name or schema")
			}
		default:
			v.addf("response_format", "text.format type %q", vStr(f["type"]))
		}
	}
}

// ---- Anthropic messages ----

var (
	vAnthropicName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	vAnthropicID   = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

func validateAnthropic(v *violations, req map[string]any) {
	forbid(v, req, "input", "instructions", "max_output_tokens", "max_completion_tokens", "contents", "response_format",
		"stop", "generationConfig", "stream_options", "reasoning", "reasoning_effort", "parallel_tool_calls")
	if vStr(req["model"]) == "" {
		v.addf("model", "missing")
	}
	maxTokens, ok := vNum(req["max_tokens"])
	if !ok || maxTokens < 1 {
		v.addf("max_tokens", "missing or not positive")
	}
	switch s := req["system"].(type) {
	case nil, string:
	case []any:
		for i, b := range s {
			if vStr(vObj(b)["type"]) != "text" || vStr(vObj(b)["text"]) == "" {
				v.addf("system", "system[%d]: not a non-empty text block", i)
			}
		}
	default:
		v.addf("system", "neither a string nor a list")
	}

	msgs := vArr(req["messages"])
	if len(msgs) == 0 {
		v.addf("messages", "empty")
	}
	thinking := vObj(req["thinking"])
	thinkingOn := vStr(thinking["type"]) == "enabled" || vStr(thinking["type"]) == "adaptive"
	seen := map[string]bool{}
	var pending []string // tool_use ids of the previous assistant message
	cacheMarks := 0
	for i, raw := range msgs {
		m := vObj(raw)
		role := vStr(m["role"])
		if role != "user" && role != "assistant" {
			v.addf("role", "messages[%d]: role %q", i, role)
		}
		if i == 0 && role != "user" {
			v.addf("anthropic_first_user", "the first message is a %s message", role)
		}
		blocks, isList := m["content"].([]any)
		if s, isStr := m["content"].(string); isStr {
			if s == "" {
				v.addf("content", "messages[%d]: empty content", i)
			}
		} else if !isList || len(blocks) == 0 {
			v.addf("content", "messages[%d]: empty content", i)
		}
		open := map[string]bool{}
		for _, id := range pending {
			open[id] = true
		}
		var uses []string
		pastResults := false
		for j, rb := range blocks {
			b := vObj(rb)
			if b["cache_control"] != nil {
				cacheMarks++
			}
			typ := vStr(b["type"])
			if typ != "tool_result" {
				pastResults = true
			}
			switch typ {
			case "text":
				if vStr(b["text"]) == "" {
					v.addf("anthropic_empty_text", "messages[%d].content[%d]: empty text block", i, j)
				}
			case "image", "document":
				src := vObj(b["source"])
				switch vStr(src["type"]) {
				case "base64":
					if vStr(src["data"]) == "" || vStr(src["media_type"]) == "" {
						v.addf("media", "messages[%d].content[%d]: base64 source without data or media_type", i, j)
					}
				case "url":
					if !strings.HasPrefix(vStr(src["url"]), "http") {
						v.addf("media", "messages[%d].content[%d]: url source %q", i, j, vStr(src["url"]))
					}
				case "text", "content", "file":
				default:
					v.addf("media", "messages[%d].content[%d]: source type %q", i, j, vStr(src["type"]))
				}
			case "tool_use":
				id := vStr(b["id"])
				if role != "assistant" {
					v.addf("role", "messages[%d].content[%d]: tool_use in a %s message", i, j, role)
				}
				if id == "" || seen[id] {
					v.addf("call_id", "messages[%d].content[%d]: missing or duplicate tool_use id %q", i, j, id)
				}
				if id != "" && !vAnthropicID.MatchString(id) {
					v.addf("call_id_charset", "messages[%d].content[%d]: tool_use id %q has characters outside [a-zA-Z0-9_-]", i, j, id)
				}
				seen[id] = true
				if !vAnthropicName.MatchString(vStr(b["name"])) {
					v.addf("call_name", "messages[%d].content[%d]: tool_use name %q", i, j, vStr(b["name"]))
				}
				if vObj(b["input"]) == nil {
					v.addf("call_args", "messages[%d].content[%d]: tool_use input is not an object", i, j)
				}
				uses = append(uses, id)
			case "tool_result":
				id := vStr(b["tool_use_id"])
				if role != "user" {
					v.addf("role", "messages[%d].content[%d]: tool_result in a %s message", i, j, role)
				}
				if !open[id] {
					v.addf("anthropic_orphan_result", "messages[%d].content[%d]: tool_result %q has no tool_use in the previous message", i, j, id)
				}
				delete(open, id)
				if pastResults {
					v.addf("anthropic_result_first", "messages[%d].content[%d]: tool_result after other content", i, j)
				}
			case "thinking":
				if role != "assistant" || vStr(b["signature"]) == "" {
					v.addf("thinking_block", "messages[%d].content[%d]: thinking block outside an assistant message or unsigned", i, j)
				}
			case "redacted_thinking", "server_tool_use", "web_search_tool_result", "search_result":
			default:
				v.addf("block_type", "messages[%d].content[%d]: type %q", i, j, typ)
			}
		}
		if len(pending) > 0 {
			var left []string
			for _, id := range pending {
				if open[id] {
					left = append(left, id)
				}
			}
			if len(left) > 0 {
				v.addf("anthropic_unanswered_call", "messages[%d]: tool_use %v have no tool_result in the next message", i, left)
			}
		}
		pending = uses
	}
	if len(pending) > 0 {
		v.addf("anthropic_unanswered_call", "tool_use %v have no tool_result at the end of the conversation", pending)
	}
	if n := len(msgs); n > 0 {
		last := vObj(msgs[n-1])
		if vStr(last["role"]) == "assistant" {
			if thinkingOn {
				v.addf("anthropic_prefill", "the conversation ends with an assistant message while thinking is on")
			}
			if t := lastText(last["content"]); t != strings.TrimRight(t, " \t\r\n") {
				v.addf("anthropic_prefill", "the final assistant message ends in whitespace")
			}
		}
	}

	names := map[string]bool{}
	for i, rt := range vArr(req["tools"]) {
		t := vObj(rt)
		if t["cache_control"] != nil {
			cacheMarks++
		}
		name := vStr(t["name"])
		if typ := vStr(t["type"]); typ != "" && typ != "custom" {
			names[name] = true // a server tool, declared by its type
			continue
		}
		if !vAnthropicName.MatchString(name) || names[name] {
			v.addf("tool_name", "tools[%d]: invalid or duplicate name %q", i, name)
		}
		names[name] = true
		if vStr(vObj(t["input_schema"])["type"]) != "object" {
			v.addf("tool_schema", "tools[%d]: input_schema.type is not object", i)
		}
	}
	for _, b := range vArr(req["system"]) {
		if vObj(b)["cache_control"] != nil {
			cacheMarks++
		}
	}
	if cacheMarks > 4 {
		v.addf("cache_control", "%d cache marks, at most 4", cacheMarks)
	}
	if tc := vObj(req["tool_choice"]); tc != nil {
		typ := vStr(tc["type"])
		switch typ {
		case "auto", "none":
		case "any", "tool":
			if len(names) == 0 {
				v.addf("tool_choice", "%s without tools", typ)
			}
			if typ == "tool" && !names[vStr(tc["name"])] {
				v.addf("tool_choice", "names the undeclared tool %q", vStr(tc["name"]))
			}
			if thinkingOn {
				v.addf("anthropic_thinking_forced_tool", "tool_choice %s while thinking is on", typ)
			}
		default:
			v.addf("tool_choice", "type %q", typ)
		}
	} else if req["tool_choice"] != nil {
		v.addf("tool_choice", "not an object")
	}
	if vStr(thinking["type"]) == "enabled" {
		budget, ok := vNum(thinking["budget_tokens"])
		if !ok || budget < 1024 {
			v.addf("anthropic_thinking_budget", "budget_tokens missing or below 1024")
		} else if budget >= maxTokens {
			v.addf("anthropic_thinking_budget", "budget_tokens %v is not below max_tokens %v", budget, maxTokens)
		}
	}
	if thinkingOn {
		if t, ok := vNum(req["temperature"]); ok && t != 1 {
			v.addf("anthropic_thinking_sampling", "temperature %v while thinking is on", t)
		}
		if _, ok := req["top_k"]; ok {
			v.addf("anthropic_thinking_sampling", "top_k while thinking is on")
		}
	}
	if t, ok := vNum(req["temperature"]); ok && (t < 0 || t > 1) {
		v.addf("temperature", "%v outside 0..1", t)
	}
	if ss, has := req["stop_sequences"]; has {
		list, ok := ss.([]any)
		if !ok {
			v.addf("stop", "stop_sequences is not a list")
		}
		for _, s := range list {
			if strings.TrimSpace(vStr(s)) == "" {
				v.addf("stop", "stop sequence empty or whitespace only")
			}
		}
	}
}

// lastText is the text of a content's last text block (or the string).
func lastText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	blocks := vArr(content)
	if len(blocks) == 0 {
		return ""
	}
	return vStr(vObj(blocks[len(blocks)-1])["text"])
}

// ---- Gemini generateContent / streamGenerateContent ----

var (
	vGeminiName      = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.:-]{0,63}$`)
	vGeminiPartKinds = []string{"text", "inlineData", "fileData", "functionCall", "functionResponse", "executableCode", "codeExecutionResult"}
)

// anthropicCountMembers are the members /v1/messages/count_tokens takes; it
// refuses any other (max_tokens included).
var anthropicCountMembers = []string{"model", "messages", "system", "tools", "tool_choice", "thinking", "mcp_servers"}

// validateAnthropicCount checks a count_tokens request: only the members
// the endpoint takes, and the messages rules of a messages request.
func validateAnthropicCount(v *violations, req map[string]any) {
	for k := range req {
		if !slices.Contains(anthropicCountMembers, k) {
			v.addf("count_member", "%q is not a member of count_tokens", k)
		}
	}
	asMessages := map[string]any{"max_tokens": 1.0}
	for _, k := range anthropicCountMembers {
		if x, ok := req[k]; ok {
			asMessages[k] = x
		}
	}
	validateAnthropic(v, asMessages)
}

// validateGeminiCount checks a countTokens request: top-level contents, or
// a generateContentRequest alone naming its model, which holds a valid
// generation request.
func validateGeminiCount(v *violations, req map[string]any) {
	inner, wrapped := req["generateContentRequest"]
	if !wrapped {
		for k := range req {
			if k != "contents" {
				v.addf("count_member", "%q is not a member of countTokens without generateContentRequest", k)
			}
		}
		validateGemini(v, req)
		return
	}
	if len(req) != 1 {
		v.addf("count_member", "generateContentRequest with other members")
	}
	gen := maps.Clone(vObj(inner))
	if !strings.HasPrefix(vStr(gen["model"]), "models/") {
		v.addf("model", "generateContentRequest.model %q is not a models/ name", vStr(gen["model"]))
	}
	delete(gen, "model")
	validateGemini(v, gen)
}

func validateGemini(v *violations, req map[string]any) {
	forbid(v, req, "messages", "input", "instructions", "max_tokens", "system", "stream", "model", "response_format",
		"tool_choice", "stop", "temperature", "system_instruction", "generation_config", "tool_config")
	contents := vArr(req["contents"])
	if len(contents) == 0 {
		v.addf("contents", "empty")
	}
	prevRole := ""
	var pending []string // function call names of the previous model content
	for i, raw := range contents {
		c := vObj(raw)
		role := vStr(c["role"])
		if role == "" {
			role = "user"
		}
		if role != "user" && role != "model" {
			v.addf("role", "contents[%d]: role %q", i, role)
		}
		if i == 0 && role != "user" {
			v.addf("gemini_first_user", "the first content is a %s content", role)
		}
		if role == prevRole {
			v.addf("gemini_alternation", "contents[%d]: two %s contents in a row", i, role)
		}
		prevRole = role
		parts := vArr(c["parts"])
		if len(parts) == 0 {
			v.addf("gemini_empty_parts", "contents[%d]: no parts", i)
		}
		var calls, results []string
		for j, rp := range parts {
			p := vObj(rp)
			kinds := 0
			for _, k := range vGeminiPartKinds {
				if _, ok := p[k]; ok {
					kinds++
				}
			}
			if kinds != 1 {
				v.addf("gemini_part", "contents[%d].parts[%d]: %d data members, want exactly one", i, j, kinds)
			}
			if fc := vObj(p["functionCall"]); fc != nil {
				if role != "model" {
					v.addf("role", "contents[%d].parts[%d]: functionCall in a %s content", i, j, role)
				}
				if vStr(fc["name"]) == "" {
					v.addf("call_name", "contents[%d].parts[%d]: functionCall without name", i, j)
				}
				if a, has := fc["args"]; has && vObj(a) == nil {
					v.addf("call_args", "contents[%d].parts[%d]: functionCall args is not an object", i, j)
				}
				calls = append(calls, vStr(fc["name"]))
			}
			if fr := vObj(p["functionResponse"]); fr != nil {
				if role != "user" {
					v.addf("role", "contents[%d].parts[%d]: functionResponse in a %s content", i, j, role)
				}
				if vObj(fr["response"]) == nil {
					v.addf("call_args", "contents[%d].parts[%d]: functionResponse response is not an object", i, j)
				}
				results = append(results, vStr(fr["name"]))
			}
			if d := vObj(p["inlineData"]); d != nil && (vStr(d["mimeType"]) == "" || vStr(d["data"]) == "") {
				v.addf("media", "contents[%d].parts[%d]: inlineData without mimeType or data", i, j)
			}
		}
		// A function call turn is answered by the next content, with one
		// response per call; responses appear nowhere else.
		if len(pending) > 0 || len(results) > 0 {
			a, b := slices.Sorted(slices.Values(pending)), slices.Sorted(slices.Values(results))
			switch {
			case len(pending) == 0:
				v.addf("gemini_orphan_response", "contents[%d]: functionResponse %v does not follow a functionCall content", i, results)
			case len(results) == 0:
				v.addf("gemini_unanswered_call", "contents[%d]: functionCall %v of the previous content have no functionResponse", i, pending)
			case !slices.Equal(a, b):
				v.addf("gemini_call_response_mismatch", "contents[%d]: functionResponse %v for functionCall %v", i, results, pending)
			}
		}
		pending = calls
	}
	if len(pending) > 0 {
		v.addf("gemini_unanswered_call", "functionCall %v have no functionResponse at the end of the conversation", pending)
	}
	if prevRole == "model" {
		v.addf("gemini_last_user", "the conversation ends with a model content")
	}

	if si := vObj(req["systemInstruction"]); si != nil {
		parts := vArr(si["parts"])
		if len(parts) == 0 {
			v.addf("system", "systemInstruction without parts")
		}
		for j, p := range parts {
			if _, ok := vObj(p)["text"].(string); !ok || len(vObj(p)) != 1 {
				v.addf("system", "systemInstruction.parts[%d]: not a text part", j)
			}
		}
	}
	names := map[string]bool{}
	for i, rt := range vArr(req["tools"]) {
		t := vObj(rt)
		if len(t) == 0 {
			v.addf("tools", "tools[%d]: empty tool", i)
		}
		decls, has := t["functionDeclarations"]
		if has && len(vArr(decls)) == 0 {
			v.addf("tools", "tools[%d]: empty functionDeclarations", i)
		}
		for j, rd := range vArr(decls) {
			d := vObj(rd)
			name := vStr(d["name"])
			if !vGeminiName.MatchString(name) || names[name] {
				v.addf("tool_name", "tools[%d].functionDeclarations[%d]: invalid or duplicate name %q", i, j, name)
			}
			names[name] = true
			if d["parameters"] != nil && d["parametersJsonSchema"] != nil {
				v.addf("tool_schema", "tools[%d].functionDeclarations[%d]: parameters and parametersJsonSchema both set", i, j)
			}
		}
	}
	if fc := vObj(vObj(req["toolConfig"])["functionCallingConfig"]); fc != nil {
		mode := vStr(fc["mode"])
		if !slices.Contains([]string{"AUTO", "ANY", "NONE", "VALIDATED"}, mode) {
			v.addf("tool_choice", "functionCallingConfig.mode %q", mode)
		}
		allowed := vArr(fc["allowedFunctionNames"])
		if len(allowed) > 0 && mode != "ANY" && mode != "VALIDATED" {
			v.addf("tool_choice", "allowedFunctionNames with mode %s", mode)
		}
		for _, n := range allowed {
			if !names[vStr(n)] {
				v.addf("tool_choice", "allowedFunctionNames names the undeclared function %q", vStr(n))
			}
		}
		if mode == "ANY" && len(names) == 0 {
			v.addf("tool_choice", "mode ANY without function declarations")
		}
	}
	gc := vObj(req["generationConfig"])
	if list, has := gc["stopSequences"]; has {
		validateStop(v, list, 5)
	}
	if gc["responseSchema"] != nil || gc["responseJsonSchema"] != nil {
		if vStr(gc["responseMimeType"]) != "application/json" {
			v.addf("response_format", "a response schema without responseMimeType application/json")
		}
		if gc["responseSchema"] != nil && gc["responseJsonSchema"] != nil {
			v.addf("response_format", "responseSchema and responseJsonSchema both set")
		}
	}
	if tc := vObj(gc["thinkingConfig"]); tc["thinkingBudget"] != nil && tc["thinkingLevel"] != nil {
		v.addf("gemini_thinking", "thinkingBudget and thinkingLevel both set")
	}
}

// ---- the validators' own tests ----

// TestValidators checks each rule against a body that follows it and one
// that breaks it, so a validator that accepts everything fails here.
func TestValidators(t *testing.T) {
	const (
		chat = "openai.chat"
		resp = "openai.responses"
		anth = "anthropic.messages"
		gem  = "gemini.generate"
	)
	tests := []struct {
		name, protocol, body string
		// want lists the rules violated, in any order; none for a valid body.
		want []string
	}{
		{"chat ok", chat, `{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":"hi"},
			{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}},{"id":"b","type":"function","function":{"name":"f","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"b","content":"1"},{"role":"tool","tool_call_id":"a","content":"2"},{"role":"assistant","content":"done"}],
			"tools":[{"type":"function","function":{"name":"f"}}],"tool_choice":{"type":"function","function":{"name":"f"}},"stop":["a","b"]}`, nil},
		{"chat unanswered", chat, `{"model":"m","messages":[{"role":"user","content":"hi"},
			{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"user","content":"?"}]}`,
			[]string{"chat_unanswered_call"}},
		{"chat unanswered at end", chat, `{"model":"m","messages":[{"role":"user","content":"hi"},
			{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`,
			[]string{"chat_unanswered_call"}},
		{"chat orphan", chat, `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"tool","tool_call_id":"a","content":"1"}]}`,
			[]string{"chat_orphan_result"}},
		{"chat late result", chat, `{"model":"m","messages":[{"role":"user","content":"hi"},
			{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"a","content":"1"},{"role":"user","content":"x"},{"role":"tool","tool_call_id":"a","content":"1"}]}`,
			[]string{"chat_orphan_result"}},
		{"chat misc", chat, `{"messages":[{"role":"robot","content":"x"},{"role":"assistant"},
			{"role":"assistant","tool_calls":[{"id":"","type":"function","function":{"name":"","arguments":"{"}}]},{"role":"tool","tool_call_id":"","content":"x"}],
			"input":[],"max_tokens":1,"max_completion_tokens":1,"tools":[{"type":"function","function":{"name":"bad name"}}],
			"tool_choice":{"type":"function","function":{"name":"g"}},"response_format":{"type":"json_object"},"stop":["1","2","3","4","5"],
			"stream_options":{"include_usage":true}}`,
			[]string{"foreign_member", "model", "max_tokens", "role", "content", "call_id", "call_name", "call_args", "tool_name", "tool_choice", "json_word", "stop", "stream_options"}},
		{"chat long id", chat, `{"model":"m","messages":[{"role":"user","content":"hi"},
			{"role":"assistant","tool_calls":[{"id":"call_0123456789012345678901234567890123456789","type":"function","function":{"name":"f","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_0123456789012345678901234567890123456789","content":"1"}]}`, []string{"call_id_length"}},
		{"chat json word", chat, `{"model":"m","messages":[{"role":"system","content":"Reply in JSON."},{"role":"user","content":"hi"}],"response_format":{"type":"json_object"}}`, nil},

		{"responses ok", resp, `{"model":"m","instructions":"s","input":[{"role":"user","content":"hi"},
			{"type":"function_call","call_id":"a","name":"f","arguments":"{}"},{"type":"custom_tool_call","call_id":"b","name":"g","input":"x"},
			{"type":"custom_tool_call_output","call_id":"b","output":"1"},{"type":"function_call_output","call_id":"a","output":"2"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}],
			"tools":[{"type":"function","name":"f"},{"type":"custom","name":"g"},{"type":"web_search"}],"tool_choice":{"type":"function","name":"f"}}`, nil},
		{"responses string input", resp, `{"model":"m","input":"hi"}`, nil},
		{"responses unanswered", resp, `{"model":"m","input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"a","name":"f","arguments":"{}"}]}`,
			[]string{"responses_unanswered_call"}},
		{"responses orphan", resp, `{"model":"m","input":[{"role":"user","content":"hi"},{"type":"function_call_output","call_id":"a","output":"1"}]}`,
			[]string{"responses_orphan_output"}},
		{"responses output before call", resp, `{"model":"m","input":[{"type":"function_call_output","call_id":"a","output":"1"},{"type":"function_call","call_id":"a","name":"f","arguments":"{}"}]}`,
			[]string{"responses_orphan_output"}},
		{"responses long id", resp, `{"model":"m","input":[{"type":"function_call","call_id":"call_01234567890123456789012345678901234567890123456789012345678901234","name":"f","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_01234567890123456789012345678901234567890123456789012345678901234","output":"1"}]}`, []string{"call_id_length"}},
		{"responses json word in instructions only", resp, `{"model":"m","instructions":"Reply in JSON.","input":[{"role":"user","content":"hi"}],"text":{"format":{"type":"json_object"}}}`,
			[]string{"json_word"}},
		{"responses misc", resp, `{"model":"m","messages":[],"stop":["x"],"input":[{"role":"tool","content":"x"},
			{"role":"user","content":[{"type":"output_text","text":"x"}]},{"type":"message","role":"assistant","content":[{"type":"text","text":"x"}]},{"type":"mystery"}],
			"tools":[{"type":"function","function":{"name":"f"}}],"tool_choice":"required_x"}`,
			[]string{"foreign_member", "foreign_member", "role", "part_type", "part_type", "item_type", "tool_name", "tool_type", "tool_choice"}},

		{"anthropic ok", anth, `{"model":"m","max_tokens":4096,"system":[{"type":"text","text":"s"}],"thinking":{"type":"enabled","budget_tokens":1024},
			"messages":[{"role":"user","content":"hi"},
			{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"sig"},{"type":"text","text":"x"},{"type":"tool_use","id":"a","name":"f","input":{}},{"type":"tool_use","id":"b","name":"f","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","content":"1"},{"type":"tool_result","tool_use_id":"a","content":"2"},{"type":"text","text":"and?"}]}],
			"tools":[{"name":"f","input_schema":{"type":"object"}}],"tool_choice":{"type":"auto"},"stop_sequences":["END"]}`, nil},
		{"anthropic prefill ok", anth, `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"{"}]}`, nil},
		{"anthropic unanswered", anth, `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"},
			{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{}}]},{"role":"user","content":"?"}]}`,
			[]string{"anthropic_unanswered_call"}},
		{"anthropic unanswered at end", anth, `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"},
			{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{}}]}]}`,
			[]string{"anthropic_unanswered_call"}},
		{"anthropic orphan", anth, `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"1"}]}]}`,
			[]string{"anthropic_orphan_result"}},
		{"anthropic result order", anth, `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"},
			{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{}}]},
			{"role":"user","content":[{"type":"text","text":"x"},{"type":"tool_result","tool_use_id":"a","content":"1"}]}]}`,
			[]string{"anthropic_result_first"}},
		{"anthropic id charset", anth, `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"},
			{"role":"assistant","content":[{"type":"tool_use","id":"call.1:x","name":"f","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call.1:x","content":"1"}]}]}`, []string{"call_id_charset"}},
		{"anthropic prefill", anth, `{"model":"m","max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2000},
			"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"Sure: "}]}`,
			[]string{"anthropic_prefill", "anthropic_prefill"}},
		{"anthropic thinking", anth, `{"model":"m","max_tokens":1000,"thinking":{"type":"enabled","budget_tokens":1000},"temperature":0.5,"top_k":5,
			"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","input_schema":{"type":"object"}}],"tool_choice":{"type":"any"}}`,
			[]string{"anthropic_thinking_budget", "anthropic_thinking_sampling", "anthropic_thinking_sampling", "anthropic_thinking_forced_tool"}},
		{"anthropic thinking budget above max", anth, `{"model":"m","max_tokens":2000,"thinking":{"type":"enabled","budget_tokens":2000},"messages":[{"role":"user","content":"hi"}]}`,
			[]string{"anthropic_thinking_budget"}},
		{"anthropic misc", anth, `{"messages":[{"role":"assistant","content":[{"type":"text","text":""}]},{"role":"system","content":""},
			{"role":"user","content":[{"type":"image","source":{"type":"base64"}},{"type":"tool_use","id":"","name":"bad name","input":"x"},{"type":"thinking","thinking":"t"},{"type":"mystery"}]}],
			"stop":["x"],"temperature":1.5,"stop_sequences":[" "],"tools":[{"name":"f","input_schema":{"type":"string"}}],"tool_choice":{"type":"tool","name":"g"}}`,
			[]string{"foreign_member", "model", "max_tokens", "anthropic_first_user", "anthropic_empty_text", "role", "content", "media", "role", "call_id",
				"call_name", "call_args", "thinking_block", "block_type", "anthropic_unanswered_call", "tool_schema", "tool_choice", "temperature", "stop"}},

		{"gemini ok", gem, `{"systemInstruction":{"parts":[{"text":"s"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]},
			{"role":"model","parts":[{"text":"x"},{"functionCall":{"name":"f","args":{}},"thoughtSignature":"s"},{"functionCall":{"name":"g","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"g","response":{}}},{"functionResponse":{"name":"f","response":{}}}]},
			{"role":"model","parts":[{"text":"done"}]},{"parts":[{"text":"more"},{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}],
			"tools":[{"functionDeclarations":[{"name":"f"},{"name":"g"}]}],"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f"]}},
			"generationConfig":{"stopSequences":["a"],"responseMimeType":"application/json","responseSchema":{"type":"OBJECT"}}}`, nil},
		{"gemini alternation", gem, `{"contents":[{"role":"user","parts":[{"text":"a"}]},{"role":"user","parts":[{"text":"b"}]}]}`, []string{"gemini_alternation"}},
		{"gemini first and last", gem, `{"contents":[{"role":"model","parts":[{"text":"a"}]}]}`, []string{"gemini_first_user", "gemini_last_user"}},
		{"gemini unanswered", gem, `{"contents":[{"role":"user","parts":[{"text":"a"}]},{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]},{"role":"user","parts":[{"text":"b"}]}]}`,
			[]string{"gemini_unanswered_call"}},
		{"gemini unanswered at end", gem, `{"contents":[{"role":"user","parts":[{"text":"a"}]},{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]}]}`,
			[]string{"gemini_unanswered_call", "gemini_last_user"}},
		{"gemini orphan", gem, `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{}}}]}]}`, []string{"gemini_orphan_response"}},
		{"gemini mismatch", gem, `{"contents":[{"role":"user","parts":[{"text":"a"}]},{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}},{"functionCall":{"name":"g","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"f","response":{}}}]}]}`, []string{"gemini_call_response_mismatch"}},
		{"gemini misc", gem, `{"model":"m","contents":[{"role":"tool","parts":[]},{"role":"model","parts":[{},{"functionResponse":{"name":"f","response":"x"}},{"inlineData":{}}]},
			{"role":"user","parts":[{"functionCall":{"args":[]}}]}],"systemInstruction":{"parts":[{"inlineData":{}}]},
			"tools":[{"functionDeclarations":[{"name":"1bad","parameters":{},"parametersJsonSchema":{}}]},{}],
			"toolConfig":{"functionCallingConfig":{"mode":"AUTO","allowedFunctionNames":["zz"]}},
			"generationConfig":{"stopSequences":["1","2","3","4","5","6"],"responseSchema":{},"thinkingConfig":{"thinkingBudget":1,"thinkingLevel":"low"}}}`,
			[]string{"foreign_member", "role", "gemini_first_user", "gemini_empty_parts", "gemini_part", "role", "call_args", "media", "gemini_orphan_response",
				"role", "call_name", "call_args", "gemini_unanswered_call", "system", "tool_name", "tool_schema", "tools", "tool_choice", "tool_choice", "stop", "response_format", "gemini_thinking"}},
		{"not json", gem, `{`, []string{"json"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := validateUpstream(tc.protocol, []byte(tc.body))
			var rules []string
			for _, line := range got {
				rule, _, _ := strings.Cut(line, ":")
				rules = append(rules, rule)
			}
			want := slices.Clone(tc.want)
			slices.Sort(rules)
			slices.Sort(want)
			if !slices.Equal(rules, want) {
				t.Errorf("rules violated:\n got  %v\n want %v\n%s", rules, want, strings.Join(got, "\n"))
			}
		})
	}
}

// validateOpenAIEmbeddings holds an embeddings request to what the API
// takes: a model, input as a string or a nonempty array of strings, a
// positive dimensions, no stream.
func validateOpenAIEmbeddings(v *violations, req map[string]any) {
	if m, _ := req["model"].(string); m == "" {
		v.addf("embed_model", "model must be a nonempty string")
	}
	switch in := req["input"].(type) {
	case string:
	case []any:
		if len(in) == 0 {
			v.addf("embed_input", "input must not be empty")
		}
		for i, x := range in {
			if _, ok := x.(string); !ok {
				v.addf("embed_input", "input[%d] is not a string", i)
			}
		}
	default:
		v.addf("embed_input", "input must be a string or an array of strings")
	}
	if d, ok := req["dimensions"]; ok {
		if n, isNum := d.(float64); !isNum || n < 1 || n != float64(int64(n)) {
			v.addf("embed_dimensions", "dimensions must be a positive integer")
		}
	}
	for _, k := range []string{"stream", "messages"} {
		if _, ok := req[k]; ok {
			v.addf("embed_member", "%s is not a member of an embeddings request", k)
		}
	}
}

// validateGeminiBatchEmbed holds a batchEmbedContents request to what the
// API takes: nonempty requests, each naming a model ("models/...") and a
// content of text parts.
func validateGeminiBatchEmbed(v *violations, req map[string]any) {
	list, _ := req["requests"].([]any)
	if len(list) == 0 {
		v.addf("batch_requests", "requests must not be empty")
	}
	for i, x := range list {
		r, _ := x.(map[string]any)
		if m, _ := r["model"].(string); !strings.HasPrefix(m, "models/") || len(m) == len("models/") {
			v.addf("batch_model", "requests[%d].model must be models/<model>", i)
		}
		content, _ := r["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		if len(parts) == 0 {
			v.addf("batch_content", "requests[%d].content.parts must not be empty", i)
		}
		for j, p := range parts {
			po, _ := p.(map[string]any)
			if _, ok := po["text"].(string); !ok || len(po) != 1 {
				v.addf("batch_content", "requests[%d].content.parts[%d] must be a text part", i, j)
			}
		}
		if d, ok := r["outputDimensionality"]; ok {
			if n, isNum := d.(float64); !isNum || n < 1 {
				v.addf("batch_dimensions", "requests[%d].outputDimensionality must be a positive integer", i)
			}
		}
	}
}
