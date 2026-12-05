package gateway

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/tokenizer"
)

func tokens(t *testing.T, lines ...string) int64 {
	t.Helper()
	n, _, err := tokenizer.Count(context.Background(), strings.Join(lines, "\n"), "o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func estimate(t *testing.T, protocol, body string) int64 {
	t.Helper()
	n, err := estimateTokens(context.Background(), convert.Default(), protocol, []byte(body))
	if err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return n
}

// The estimate counts the request as its generation protocol's inbound side
// parses it: the text of the IR in order, and fixed amounts for media.
func TestEstimateAnthropicTokens(t *testing.T) {
	body := `{"model":"m","system":[{"type":"text","text":"Be brief."}],
		"tools":[{"name":"get_weather","description":"Weather","input_schema":{"type":"object"}},
			{"type":"web_search_20250305","name":"web_search","user_location":{"city":"Paris"}}],
		"messages":[{"role":"user","content":[{"type":"text","text":"Hi"},{"type":"image","source":{"type":"url","url":"u"}},
			{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"x"}}]},
		{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"get_weather","input":{"city": "Paris"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"18C"},
			{"type":"image","source":{"type":"base64","media_type":"image/png","data":"x"}}]}]}]}`
	want := tokens(t, "Be brief.", "user", "Hi", "assistant", "get_weather", `{"city":"Paris"}`, "tool", "18C",
		"get_weather", "Weather", `{"type":"object"}`, "web_search", `{"city":"Paris"}`) + 2*anthropicImageTokens + fileTokens
	if got := estimate(t, "anthropic.count_tokens", body); got != want {
		t.Fatalf("got %d, want %d", got, want)
	}
	if got, want := estimate(t, "anthropic.count_tokens", `{"model":"m","system":"S","messages":[{"role":"user","content":"Hello"}]}`),
		tokens(t, "S", "user", "Hello"); got != want {
		t.Fatalf("string content: got %d, want %d", got, want)
	}
}

func TestEstimateGeminiTokens(t *testing.T) {
	req := `{"systemInstruction":{"parts":[{"text":"Be brief."}]},"tools":[{"functionDeclarations":[{"name":"f"}]}],
		"contents":[{"role":"user","parts":[{"text":"Hi"},{"inlineData":{"mimeType":"image/png","data":"x"}},
			{"fileData":{"mimeType":"application/pdf","fileUri":"files/a"}},{"inlineData":{"mimeType":"audio/wav","data":"x"}},
			{"fileData":{"mimeType":"video/mp4","fileUri":"files/v"}}]},
		{"role":"model","parts":[{"functionCall":{"name":"f","args":{"a": 1}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":"ok"}}}]}]}`
	// Media the IR cannot hold (audio, video, a Gemini file URI) counts too.
	want := tokens(t, "Be brief.", "user", "Hi", "assistant", "f", `{"a":1}`, "tool", "ok", "f") +
		geminiImageTokens + fileTokens + audioTokens + videoTokens
	snake := strings.NewReplacer("systemInstruction", "system_instruction", "functionDeclarations", "function_declarations",
		"inlineData", "inline_data", "mimeType", "mime_type", "fileData", "file_data", "functionCall", "function_call").Replace(req)
	for name, body := range map[string]string{"plain": req, "wrapped": `{"generateContentRequest":` + req + `}`,
		"snake_case": `{"generate_content_request":` + snake + `}`} {
		if got := estimate(t, "gemini.count_tokens", body); got != want {
			t.Errorf("%s: got %d, want %d", name, got, want)
		}
	}
	if _, err := estimateTokens(context.Background(), convert.Default(), "gemini.count_tokens", []byte("{")); err == nil {
		t.Error("invalid JSON estimated")
	}
	// A protocol without an inbound side has no estimate.
	if _, err := estimateTokens(context.Background(), convert.NewRegistry(), "gemini.count_tokens", []byte(req)); err == nil {
		t.Error("estimated without an inbound side")
	}
}

func TestCountReply(t *testing.T) {
	// The writer of the protocol's inbound side writes it, else the
	// protocol's own shape.
	for _, reg := range []*convert.Registry{convert.Default(), convert.NewRegistry()} {
		if got := string(countReply(context.Background(), reg, "anthropic.count_tokens", 12)); got != `{"input_tokens":12}` {
			t.Errorf("anthropic %s", got)
		}
		if got := string(countReply(context.Background(), reg, "gemini.count_tokens", 12)); got != `{"totalTokens":12}` {
			t.Errorf("gemini %s", got)
		}
	}
}

// An account type without a count_tokens endpoint answers it locally:
// no upstream request, no slot, only the count in the reply (§8).
func TestLocalCountTokens(t *testing.T) {
	e := newEnv(t, func(e *env) { e.man.AccountTypes[0].Platforms[0].Endpoints = []string{"messages"} })
	e.accounts.accounts[1].MaxConcurrency = 1
	e.slots.inUse["account:1"] = 1
	r := e.do("/v1/messages/count_tokens", body(testModel, false), nil)
	if want := fmt.Sprintf(`{"input_tokens":%d}`, tokens(t, "user", "hello there")); r.status != 200 || string(r.body) != want {
		t.Fatalf("%d %s, want %s", r.status, r.body, want)
	}
	for k := range r.header {
		if k != "Content-Type" && k != "Content-Length" && k != "Date" && k != "X-Request-Id" {
			t.Errorf("extra response header %s", k)
		}
	}
	rec := e.record()
	if rec.UpstreamProtocol != upstreamLocal || rec.AccountID == nil || !rec.Success || rec.StatusCode != 200 {
		t.Fatalf("record %+v", rec)
	}
	if rec.Conversion == nil || rec.Conversion.Grade != "local" {
		t.Errorf("conversion trace %+v", rec.Conversion)
	}
	if len(e.up.calls) != 0 || e.slots.inUse["account:1"] != 1 {
		t.Fatalf("upstream calls %d, slots %v", len(e.up.calls), e.slots.inUse)
	}

	r = e.do("/v1/messages/count_tokens", "not an object", nil)
	if r.status != 400 {
		t.Fatalf("invalid body: %d %s", r.status, r.body)
	}
}

// countEnv is newEnv with the built-in converters and an account type of
// newapi's shape: Anthropic's endpoints, Gemini generation without Gemini's
// count endpoint.
func countEnv(t *testing.T) *env {
	t.Helper()
	return newEnv(t, func(e *env) {
		e.conv = convert.Default()
		at := &e.gen.accountTypes[0].Type
		at.Platforms = append(slices.Clone(at.Platforms),
			manifest.AccountPlatform{Platform: manifest.PlatformGemini, Answer: manifest.AnswerPassthrough, Endpoints: []string{"generate_content"}})
	})
}

func geminiCount(e *env, body map[string]any) result {
	e.t.Helper()
	return e.do("/v1beta/models/"+testModel+":countTokens", body, map[string]string{"x-api-key": "", "x-goog-api-key": testKey})
}

var geminiCountBody = map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello there"}}}}}

// A Gemini count on a type declaring gemini.generate but no
// gemini.count_tokens (newapi's shape) is served - not 404 - through the
// conversion to the Anthropic count it declares: native, then converted,
// then local (§8).
func TestConvertedCountTokens(t *testing.T) {
	e := countEnv(t)
	r := geminiCount(e, geminiCountBody)
	if r.status != 200 || string(r.body) != `{"totalTokens":42}` {
		t.Fatalf("%d %s", r.status, r.body)
	}
	rec := e.record()
	if !rec.Success || rec.UpstreamProtocol != "anthropic.count_tokens" || rec.Conversion == nil || rec.Conversion.Grade != "fair" {
		t.Fatalf("record %+v conversion %+v", rec, rec.Conversion)
	}
	up := e.up.last()
	if up.path != "/v1/messages/count_tokens" || !gjson.GetBytes(up.body, "messages").IsArray() ||
		gjson.GetBytes(up.body, "contents").Exists() || gjson.GetBytes(up.body, "max_tokens").Exists() ||
		gjson.GetBytes(up.body, "model").String() != testModel {
		t.Fatalf("upstream %s %s", up.path, up.body)
	}
}

// The converted count falls back to the local estimate when the upstream
// count fails or the account's loss policy refuses the conversion: the
// client gets a count, not an error, and the record names the local route.
func TestConvertedCountTokensFallsBack(t *testing.T) {
	estimate := fmt.Sprintf(`{"totalTokens":%d}`, tokens(t, "user", "hello there"))
	local := func(e *env, r result, sent int) {
		t.Helper()
		if r.status != 200 || string(r.body) != estimate {
			t.Fatalf("%d %s, want %s", r.status, r.body, estimate)
		}
		rec := e.record()
		if !rec.Success || rec.StatusCode != 200 || rec.UpstreamProtocol != upstreamLocal || rec.Attempts != 1 ||
			rec.Conversion == nil || rec.Conversion.Grade != "local" {
			t.Fatalf("record %+v conversion %+v", rec, rec.Conversion)
		}
		if n := len(e.up.keys()); n != sent {
			t.Fatalf("%d upstream calls, want %d", n, sent)
		}
	}
	t.Run("upstream failed", func(t *testing.T) {
		e := countEnv(t)
		for _, key := range []string{"acc-1", "acc-2", "acc-3"} {
			e.up.set(key, &upstreamRule{status: 500})
		}
		local(e, geminiCount(e, geminiCountBody), 1)
		// Answered by the upstream with an error status the plugin
		// returns to the client, alike.
		e.up.set("acc-1", &upstreamRule{status: 400})
		local(e, geminiCount(e, geminiCountBody), 2)
	})
	t.Run("losses refused", func(t *testing.T) {
		e := countEnv(t)
		e.auth.keys[testKey].Group.ConversionLossPolicy = core.LossPolicyStrict
		body := map[string]any{"contents": geminiCountBody["contents"],
			"safetySettings": []any{map[string]any{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_NONE"}}}
		local(e, geminiCount(e, body), 0)
	})
}
