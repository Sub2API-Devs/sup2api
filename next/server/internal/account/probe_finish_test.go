package account

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/shopspring/decimal"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// A probe is ok only for a complete reply that ended normally, has a time
// limit, reports the reply's usage and leaves a free usage record
// (CONTRACTS §163).

// probeSettler keeps the usage records a probe submits.
type probeSettler struct {
	mu   sync.Mutex
	recs []*core.UsageRecord
}

func (s *probeSettler) Submit(rec *core.UsageRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs = append(s.recs, rec)
}

func (s *probeSettler) last(t *testing.T) *core.UsageRecord {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.recs) == 0 {
		t.Fatal("no usage record")
	}
	return s.recs[len(s.recs)-1]
}

// probePricer prices every model but "unpriced".
type probePricer struct{ core.Pricer }

func (probePricer) Resolve(_ context.Context, q core.PriceQuery, _ int64, levels core.RateLevels) (*core.PriceRule, core.RateLevels, error) {
	if q.Model == "unpriced" || q.GroupID != 0 {
		return nil, levels, core.ErrPriceNotConfigured
	}
	return &core.PriceRule{ID: 7, Model: q.Model, Mode: "expression", Expression: "p + c"}, levels, nil
}

// answer makes the upstream answer every authorized request with body.
func (pe *probeEnv) answerWith(contentType, body string) {
	pe.up.mu.Lock()
	defer pe.up.mu.Unlock()
	pe.up.serve = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(body))
	}
}

const (
	chatAnswer = `{"id":"c","object":"chat.completion","created":1,"model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"1 2"},` +
		`"finish_reason":%q}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`
	anthropicAnswer = `{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"1 2"}],` +
		`"stop_reason":%q,"usage":{"input_tokens":6,"output_tokens":4}}`
	geminiAnswer = `{"candidates":[{"content":{"parts":[{"text":"1 2"}],"role":"model"},"index":0,"finishReason":%q}],` +
		`"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":2,"totalTokenCount":9}}`
	responsesHead = "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"r","object":"response","status":"in_progress","model":"gpt-5","output":[]}}` + "\n\n" +
		"event: response.output_item.added\n" +
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"m","type":"message","status":"in_progress","role":"assistant","content":[]}}` + "\n\n" +
		"event: response.content_part.added\n" +
		`data: {"type":"response.content_part.added","item_id":"m","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}` + "\n\n" +
		"event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"1 2 3"}` + "\n\n"
	responsesIncomplete = "event: response.incomplete\n" +
		`data: {"type":"response.incomplete","response":{"id":"r","object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},` +
		`"model":"gpt-5","output":[{"id":"m","type":"message","status":"incomplete","role":"assistant","content":[{"type":"output_text","text":"1 2 3","annotations":[]}]}],` +
		`"usage":{"input_tokens":5,"output_tokens":16,"total_tokens":21}}}` + "\n\n"
)

func sprintf(format, v string) string { return strings.Replace(format, "%q", `"`+v+`"`, 1) }

// Only the normal end of a reply is ok: every other end, and a stream cut
// before its end, is an incomplete answer that still returns its text, its
// end and its usage.
func TestProbeAccountModelFinishReasons(t *testing.T) {
	pe := setupProbe(t)
	chat := pe.account("openai", "apikey", probeKey, "")
	claude := pe.account("anthropic", "apikey", probeKey, "")
	gemini := pe.account("gemini", "apikey", probeKey, "")
	codex := pe.account("codex", "oauth", probeKey, "")
	for _, tc := range []struct {
		name, contentType, body string
		id                      int64
		model, finish, text     string
		in, out                 int64
	}{
		{"chat stop", "application/json", sprintf(chatAnswer, "stop"), chat, "gpt-4o", "stop", "1 2", 5, 3},
		{"chat length", "application/json", sprintf(chatAnswer, "length"), chat, "gpt-4o", "length", "1 2", 5, 3},
		{"chat content filter", "application/json", sprintf(chatAnswer, "content_filter"), chat, "gpt-4o", "content_filter", "1 2", 5, 3},
		// A non-standard end of a Chat upstream is no normal end.
		{"chat eos", "application/json", sprintf(chatAnswer, "eos"), chat, "gpt-4o", "other", "1 2", 5, 3},
		{"chat tool calls", "application/json", sprintf(chatAnswer, "tool_calls"), chat, "gpt-4o", "tool_calls", "1 2", 5, 3},
		{"anthropic end_turn", "application/json", sprintf(anthropicAnswer, "end_turn"), claude, "claude-x", "stop", "1 2", 6, 4},
		{"anthropic stop_sequence", "application/json", sprintf(anthropicAnswer, "stop_sequence"), claude, "claude-x", "stop", "1 2", 6, 4},
		{"anthropic refusal", "application/json", sprintf(anthropicAnswer, "refusal"), claude, "claude-x", "refusal", "1 2", 6, 4},
		{"anthropic max_tokens", "application/json", sprintf(anthropicAnswer, "max_tokens"), claude, "claude-x", "length", "1 2", 6, 4},
		{"anthropic pause_turn", "application/json", sprintf(anthropicAnswer, "pause_turn"), claude, "claude-x", "other", "1 2", 6, 4},
		{"gemini STOP", "application/json", sprintf(geminiAnswer, "STOP"), gemini, "gemini-x", "stop", "1 2", 7, 2},
		{"gemini SAFETY", "application/json", sprintf(geminiAnswer, "SAFETY"), gemini, "gemini-x", "content_filter", "1 2", 7, 2},
		{"gemini OTHER", "application/json", sprintf(geminiAnswer, "OTHER"), gemini, "gemini-x", "other", "1 2", 7, 2},
		{"responses incomplete", "text/event-stream", responsesHead + responsesIncomplete, codex, "gpt-5", "length", "1 2 3", 5, 16},
		{"responses cut", "text/event-stream", responsesHead, codex, "gpt-5", "", "1 2 3", 0, 0},
	} {
		pe.answerWith(tc.contentType, tc.body)
		out, err := pe.probe(tc.id, tc.model, 0)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		ok := tc.finish == "stop"
		code := map[bool]string{true: "", false: "incomplete_answer"}[ok]
		if out.GetOk() != ok || out.GetErrorCode() != code || out.GetFinishReason() != tc.finish || out.GetText() != tc.text ||
			out.GetInputTokens() != tc.in || out.GetOutputTokens() != tc.out || out.GetStatusCode() != 200 {
			t.Fatalf("%s: %v", tc.name, out)
		}
		if !ok && tc.finish != "" && !strings.Contains(out.GetErrorMessage(), tc.finish) {
			t.Fatalf("%s: the message does not name the reason: %q", tc.name, out.GetErrorMessage())
		}
	}
}

// A probe that does not finish within its time limit answers probe_timeout
// with the text received so far.
func TestProbeAccountModelTimeout(t *testing.T) {
	pe := setupProbe(t)
	id := pe.account("codex", "oauth", probeKey, "")
	pe.up.mu.Lock()
	pe.up.serve = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(responsesHead))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	pe.up.mu.Unlock()
	out, err := pe.svc.ProbeAccountModel(context.Background(), "modelcheck", &pluginv1.ProbeAccountModelRequest{
		AccountId: id, Model: "gpt-5", Prompt: "count", TimeoutSeconds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if out.GetOk() || out.GetErrorCode() != "probe_timeout" || out.GetText() != "1 2 3" || out.GetFinishReason() != "" ||
		!strings.Contains(out.GetErrorMessage(), "1s") {
		t.Fatalf("probe: %v", out)
	}
}

// Every probe sent leaves a free record without a user whose source is the
// calling plugin, priced for reference at the model's global price; a model
// without one has no price.
func TestProbeAccountModelUsageRecord(t *testing.T) {
	pe := setupProbe(t)
	settler := &probeSettler{}
	pe.svc.d.Usage, pe.svc.d.Pricer = settler, probePricer{}
	id := pe.account("openai", "apikey", probeKey, `model_mapping = $2::jsonb`, `{"gpt-4o":"gpt-4o-2026"}`)
	pe.answerWith("application/json", sprintf(chatAnswer, "stop"))
	out, err := pe.probe(id, "gpt-4o", 0)
	if err != nil || !out.GetOk() {
		t.Fatalf("probe: %v %v", out, err)
	}
	rec := settler.last(t)
	if rec.SourcePlugin != "modelcheck" || rec.UserID != 0 || rec.APIKeyID != 0 || rec.GroupID != 0 || rec.Billable ||
		rec.AccountID == nil || *rec.AccountID != id || rec.PluginKey != "openai" || rec.AccountType != "apikey" ||
		rec.Platform != "openai" || rec.Protocol != "openai.chat" || rec.UpstreamProtocol != "openai.chat" || rec.Endpoint != "/v1/chat/completions" ||
		rec.Model != "gpt-4o" || rec.UpstreamModel != "gpt-4o-2026" || !rec.Success || rec.StatusCode != 200 || rec.ErrorType != "" ||
		rec.Tokens.Input != 5 || rec.Tokens.Output != 3 || !rec.RateMultiplier.Equal(decimal.NewFromInt(1)) ||
		rec.Price == nil || rec.Price.ID != 7 || !strings.HasPrefix(rec.RequestID, "probe-") || rec.RequestID != pe.plat.lastExec(t).GetMeta().GetRequestId() ||
		rec.CreatedAt.IsZero() {
		t.Fatalf("record: %+v", rec)
	}
	// A failed probe is recorded too, with why.
	pe.answerWith("application/json", sprintf(chatAnswer, "length"))
	if _, err := pe.probe(id, "gpt-4o", 0); err != nil {
		t.Fatal(err)
	}
	if rec := settler.last(t); rec.Success || rec.ErrorType != "incomplete_answer" || rec.Tokens.Output != 3 {
		t.Fatalf("failed probe record: %+v", rec)
	}
	unpriced := pe.account("openai", "apikey", probeKey, "")
	if _, err := pe.probe(unpriced, "unpriced", 0); err != nil {
		t.Fatal(err)
	}
	if rec := settler.last(t); rec.Price != nil || rec.Model != "unpriced" {
		t.Fatalf("unpriced record: %+v", rec)
	}
}

// A probe reads the whole answer, however long: a streamed reply past the
// 512 KiB once read is decoded to its end, through Execute and through
// ExecuteStream (CONTRACTS §163.2 item 7).
func TestProbeAccountModelLongAnswer(t *testing.T) {
	pe := setupProbe(t)
	codex := pe.account("codex", "oauth", probeKey, "")
	bedrock := pe.account("bedrock", "aws", probeKey, "")
	chunk := strings.Repeat("x", 1<<10)
	const chunks = 1 << 10 // 1 MiB of text
	want := strings.Repeat(chunk, chunks)
	delta := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"` + chunk + `"}` + "\n\n"
	completed := "event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"r","object":"response","status":"completed","model":"gpt-5","output":[],` +
		`"usage":{"input_tokens":5,"output_tokens":9,"total_tokens":14}}}` + "\n\n"
	head := responsesHead[:strings.LastIndex(responsesHead, "event: response.output_text.delta")]
	pe.up.mu.Lock()
	pe.up.serve = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(strings.Replace(sprintf(anthropicAnswer, "end_turn"), `"text":"1 2"`, `"text":"`+want+`"`, 1)))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(head))
		for range chunks {
			_, _ = w.Write([]byte(delta))
			w.(http.Flusher).Flush()
		}
		_, _ = w.Write([]byte(completed))
	}
	pe.up.mu.Unlock()
	for _, tc := range []struct {
		name  string
		id    int64
		model string
	}{{"codex stream", codex, "gpt-5"}, {"bedrock answer", bedrock, "claude-x"}} {
		out, err := pe.probe(tc.id, tc.model, 0)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !out.GetOk() || out.GetFinishReason() != "stop" || len(out.GetText()) != len(want) || out.GetText() != want {
			t.Fatalf("%s: ok=%v code=%q msg=%q finish=%q text=%d bytes", tc.name, out.GetOk(), out.GetErrorCode(),
				out.GetErrorMessage(), out.GetFinishReason(), len(out.GetText()))
		}
	}
}
