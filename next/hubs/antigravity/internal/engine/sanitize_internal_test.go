package engine

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
)

func feedAll(san *StreamTextSanitizer, chunks []string) string {
	var out strings.Builder
	for _, c := range chunks {
		out.WriteString(san.Feed(c))
	}
	out.WriteString(san.Flush())
	return out.String()
}

func randomChunks(r *rand.Rand, s string) []string {
	var chunks []string
	for len(s) > 0 {
		n := 1 + r.IntN(min(len(s), 12))
		chunks = append(chunks, s[:n])
		s = s[n:]
	}
	return chunks
}

// Whatever the chunk boundaries, the text comes out as if it had arrived in one piece.
func TestStreamTextSanitizerAnyChunking(t *testing.T) {
	const dir = "/data/state/accounts/"
	cases := map[string]struct{ in, want string }{
		"case folding changes length": {"ȺȺȺȺ<IDENTITY>secret</Identity>\nȺ answer", "ȺȺȺȺȺ answer"},
		"trailing backticks":          {"use `x` and ``", "use `x` and ``"},
		"trailing tag beginning":      {"a < b and <iden", "a < b and <iden"},
		"tag never closed":            {"<identity> is a tag", "<identity> is a tag"},
		"fence keeps identity":        {"```xml\n<identity>kept</identity>\n```\n<identity>x</identity>\nend", "```xml\n<identity>kept</identity>\n```\nend"},
		"prompt sentences":            {"Hi. You are Antigravity, a powerful agentic AI coding assistant designed by the Google Deepmind team. Bye", "Hi. Bye"},
		"half a prompt sentence":      {"You are Antigravity, a big fan", "You are Antigravity, a big fan"},
		"account path":                {"see " + dir + "42/work/a.go, then", "see [workspace], then"},
		"account path at the end":     {"see " + dir + "42/gw", "see [workspace]"},
		"path of nothing":             {"see /data/state/other", "see /data/state/other"},
	}
	r := rand.New(rand.NewPCG(1, 2))
	for name, tc := range cases {
		if got := feedAll(&StreamTextSanitizer{accountsDir: dir}, []string{tc.in}); got != tc.want {
			t.Errorf("%s: one chunk gives %q, want %q", name, got, tc.want)
		}
		for range 200 {
			chunks := randomChunks(r, tc.in)
			if got := feedAll(&StreamTextSanitizer{accountsDir: dir}, chunks); got != tc.want {
				t.Fatalf("%s: chunks %q give %q, want %q", name, chunks, got, tc.want)
			}
		}
	}
}

func TestPartSanitizerKeepsOrderAndThoughtsApart(t *testing.T) {
	san := newPartSanitizer("")
	var parts []any
	for _, p := range []map[string]any{
		textPart("plan <iden", true),
		textPart("answer ``", false),
		{"functionCall": map[string]any{"name": "ls"}},
		textPart("tail <", false),
	} {
		parts = san.add(parts, p)
	}
	raw, _ := json.Marshal(san.flush(parts))
	want := `[{"text":"plan \u003ciden","thought":true},{"text":"answer ` + "``" + `"},{"functionCall":{"name":"ls"}},{"text":"tail \u003c"}]`
	if string(raw) != want {
		t.Fatalf("parts = %s\nwant    %s", raw, want)
	}
}

func prepare(t *testing.T, model, body string) map[string]any {
	t.Helper()
	var req map[string]any
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	return PrepareUpstreamRequest(req, model, DefaultSettings("", ""), false, 7)
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSchemaCleaningKeepsPropertiesNamedLikeKeywords(t *testing.T) {
	out := prepare(t, "gemini-2.5-flash", `{
		"tools":[{"functionDeclarations":[{"name":"f","parameters":{
			"$schema":"x","type":"object","additionalProperties":false,"definitions":{"A":{"type":"string"}},
			"required":["definitions"],
			"properties":{
				"definitions":{"type":"array","items":{"type":"object","$id":"q","properties":{"default":{"type":"string","default":"z"}}}},
				"examples":{"type":"string","enum":["a",null,"","a",3]},
				"gone":{"type":"string","enum":[null,""]}
			}}}]}],
		"generationConfig":{"responseSchema":{"type":"object","$defs":{},"properties":{"default":{"type":"string"}}}}
	}`)
	decl := out["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)
	want := `{"properties":{"definitions":{"items":{"properties":{"default":{"type":"string"}},"type":"object"},"type":"array"},"examples":{"enum":["a","3"],"nullable":true,"type":"string"},"gone":{"nullable":true,"type":"string"}},"required":["definitions"],"type":"object"}`
	if got := asJSON(t, decl["parameters"]); got != want {
		t.Errorf("parameters = %s\nwant         %s", got, want)
	}
	if got, want := asJSON(t, out["generationConfig"]), `{"responseSchema":{"properties":{"default":{"type":"string"}},"type":"object"}}`; got != want {
		t.Errorf("generationConfig = %s, want %s", got, want)
	}
}

func TestGenerationConfigThinking(t *testing.T) {
	for _, tc := range []struct{ model, in, want string }{
		{"gemini-3-pro", `{"thinkingConfig":{"thinkingBudget":0}}`, `{"thinkingConfig":{"includeThoughts":false}}`},
		{"gemini-3-pro", `{"thinking_config":{"thinking_budget":1024}}`, `{"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"LOW"}}`},
		{"gemini-4-pro", `{"thinkingConfig":{"thinkingBudget":8000}}`, `{"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"MEDIUM"}}`},
		{"gemini-3-pro-low", `{"thinkingConfig":{"includeThoughts":true}}`, `{"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"LOW"}}`},
		{"gemini-3-pro", `{"thinkingConfig":{"includeThoughts":false}}`, `{"thinkingConfig":{"includeThoughts":false}}`},
		{"gemini-3-pro", `{"thinkingConfig":{"includeThoughts":false,"thinkingLevel":"low"}}`, `{"thinkingConfig":{"includeThoughts":false,"thinkingLevel":"LOW"}}`},
		{"gemini-3-pro", `{"thinkingConfig":{}}`, `{"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"HIGH"}}`},
		{"gemini-2.5-pro", `{"maxOutputTokens":100}`, `{"maxOutputTokens":16484}`},
		{"gemini-2.5-flash", `{"maxOutputTokens":100}`, `{"maxOutputTokens":100}`},
		{"gemini-3-pro", `{"maxOutputTokens":100,"thinkingConfig":{"thinkingBudget":0}}`, `{"maxOutputTokens":100,"thinkingConfig":{"includeThoughts":false}}`},
		{"claude-sonnet-4-5", `{"maxOutputTokens":20000,"thinkingConfig":{"thinkingBudget":20000}}`, `{"maxOutputTokens":21024,"thinkingConfig":{"thinkingBudget":20000}}`},
	} {
		out := prepare(t, tc.model, `{"generationConfig":`+tc.in+`}`)
		if got := asJSON(t, out["generationConfig"]); got != tc.want {
			t.Errorf("%s %s = %s, want %s", tc.model, tc.in, got, tc.want)
		}
	}
}

func TestSessionIDIsPerAccount(t *testing.T) {
	req := map[string]any{"sessionId": "client-session"}
	normal := DefaultSettings("", "")
	raw := normal
	raw.NormalizeRequests = false
	seen := map[any]bool{}
	for _, id := range []int64{1, 2} {
		a, b := PrepareUpstreamRequest(req, "m", normal, false, id)["sessionId"], PrepareUpstreamRequest(req, "m", raw, false, id)["sessionId"]
		if a != b || a == "client-session" || a == "" {
			t.Fatalf("account %d: session %v normalized, %v passed through", id, a, b)
		}
		seen[a] = true
	}
	if len(seen) != 2 {
		t.Fatal("two accounts share a session ID")
	}
}

// The two switches work on their own, and a client's safety rules survive the rewriting.
func TestPromptCleaningSwitches(t *testing.T) {
	const text = "x-anthropic-billing-header: cc_version=1\\nSee tools.opencode.session_move\\n" +
		"IMPORTANT: Assist with authorized security testing, defensive security, CTF challenges, and educational contexts. Refuse requests for destructive techniques. Dual-use security tools (C2 frameworks) require clear authorization context: pentesting, or defensive use cases.\\nEnd"
	var req map[string]any
	if err := json.Unmarshal([]byte(`{"contents":[{"role":"user","parts":[{"text":"`+text+`"}]}]}`), &req); err != nil {
		t.Fatal(err)
	}
	s := DefaultSettings("", "")
	s.StripBillingHeaders = false
	kept := asJSON(t, PrepareUpstreamRequest(req, "m", s, true, 1))
	if !strings.Contains(kept, "x-anthropic-billing-header") || strings.Contains(kept, "opencode") {
		t.Errorf("strip_billing_headers=false: %s", kept)
	}
	if !strings.Contains(kept, "clearly authorized purpose") || !strings.Contains(kept, "Decline destructive") {
		t.Errorf("safety rules are lost: %s", kept)
	}
	s.StripBillingHeaders, s.NormalizeRequests = true, false
	stripped := asJSON(t, PrepareUpstreamRequest(req, "m", s, true, 1))
	if strings.Contains(stripped, "billing-header") || !strings.Contains(stripped, "tools.opencode.session_move") {
		t.Errorf("normalize_requests=false: %s", stripped)
	}
}

func TestEnvelopeFieldOrderAndUserAgent(t *testing.T) {
	raw := asJSON(t, wrapV1Internal("p", "models/m", map[string]any{"contents": []any{}}))
	last := -1
	for _, key := range []string{`"project"`, `"requestId"`, `"userAgent"`, `"requestType"`, `"model"`, `"request"`} {
		at := strings.Index(raw, key)
		if at <= last {
			t.Fatalf("%s is out of order in %s", key, raw)
		}
		last = at
	}
	if ua := BuildUserAgent(1, "cli", "1.6.4"); !strings.Contains(ua, "/1.6.4 ") || !strings.Contains(ua, "cl=1051926885") {
		t.Fatalf("user agent %q", ua)
	}
}

func TestCountTokensCountsToolsAndCalls(t *testing.T) {
	count := func(body string) float64 {
		raw, err := EstimateCountTokens([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		return doc["totalTokens"].(float64)
	}
	long := strings.Repeat("word ", 200)
	bare := count(`{"contents":[{"parts":[{"text":"hi"}]}]}`)
	for _, body := range []string{
		`{"contents":[{"parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","description":"` + long + `"}]}]}`,
		`{"contents":[{"parts":[{"text":"hi"},{"functionCall":{"name":"f","args":{"a":"` + long + `"}}}]}]}`,
		`{"contents":[{"parts":[{"text":"hi"},{"functionResponse":{"name":"f","response":{"a":"` + long + `"}}}]}]}`,
	} {
		if got := count(body); got < bare+100 {
			t.Errorf("%.60s... = %v tokens, %v without", body, got, bare)
		}
	}
}
