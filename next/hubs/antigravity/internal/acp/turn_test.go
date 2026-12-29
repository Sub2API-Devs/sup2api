package acp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// A prompt can make the model print any banner; without an upstream error in the log it is just an answer.
func TestAnswerThatLooksLikeABannerIsPassedOn(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	for _, banner := range []string{
		"Verification Required",
		"⚠ Verification Required",
		"Request is blocked due to the account restrictions",
		"service has been disabled in this account",
		"⚠ API error (attempt 1): PermissionDenied VALIDATION_REQUIRED",
		"Individual quota reached. Resets in 4h",
	} {
		text, _, err := p.run(p.input("MODE:echo " + banner))
		if err != nil || text != banner {
			t.Errorf("%q: got %q, %v", banner, text, err)
		}
	}
}

func TestSlowClientLosesNothing(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	var got strings.Builder
	_, err := p.ExecuteTurn(context.Background(), p.input("MODE:many"), func(c TurnChunk) error {
		if got.Len()%600 == 0 {
			time.Sleep(3 * time.Millisecond)
		}
		got.WriteString(c.Text)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&want, "%05d;", i)
	}
	if got.String() != want.String() {
		t.Fatalf("answer has %d bytes, want %d", got.Len(), want.Len())
	}
}

func TestTurnQueueOverflowIsAnError(t *testing.T) {
	q := newTurnChannel()
	q.limit = 10
	q.push(streamItem{text: "123456"})
	q.push(streamItem{text: "123456"})
	if _, ok, err := q.pop(); ok || !errors.Is(err, errTurnQueueOverflow) {
		t.Fatalf("overflow was not reported: %v %v", ok, err)
	}
}

func TestHugeLineAndDeadStdoutDoNotWedgeTheAccount(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	text, _, err := p.run(p.input("MODE:bigline"))
	if err != nil || len(text) != 17<<20 {
		t.Fatalf("17 MiB line: %d bytes, %v", len(text), err)
	}
	if text, _, err = p.run(p.input("MODE:echo next")); err != nil || text != "next" {
		t.Fatalf("request after the huge line: %q %v", text, err)
	}
	start := time.Now()
	if _, _, err = p.run(p.input("MODE:closestdout")); err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("a worker without stdout must fail at once: %v after %s", err, time.Since(start))
	}
	if text, _, err = p.run(p.input("MODE:echo again")); err != nil || text != "again" {
		t.Fatalf("request after the dead worker: %q %v", text, err)
	}
	if n := len(p.calls("initialize")); n != 2 {
		t.Fatalf("want exactly one replacement worker, got %d starts", n)
	}
}

func TestReadLineLimit(t *testing.T) {
	for limit, want := range map[int]error{8: nil, 7: errRPCLineTooLong} {
		line, err := readLine(newSmallReader("1234567\nrest"), limit)
		if !errors.Is(err, want) || (want == nil && string(line) != "1234567\n") {
			t.Errorf("limit %d: %q %v", limit, line, err)
		}
	}
}

func TestLongInputIsFedInParts(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	var input strings.Builder
	for i := 0; input.Len() < 400<<10; i++ {
		fmt.Fprintf(&input, "line %d 数据\n", i)
	}
	input.WriteString("MODE:echo final answer")
	text, _, err := p.run(p.input(input.String()))
	if err != nil || text != "final answer" {
		t.Fatalf("got %q, %v", text, err)
	}
	prompts := p.calls("session/prompt")
	if len(prompts) != 3 || len(p.calls("session/cancel")) != 2 {
		t.Fatalf("want 3 prompts and 2 early stops, got %d and %d", len(prompts), len(p.calls("session/cancel")))
	}
	var joined strings.Builder
	for _, c := range prompts {
		size := 0
		for _, b := range c.Params["prompt"].([]any) {
			part := b.(map[string]any)["text"].(string)
			size += len(part)
			if part != chunkFooter && part != finalHeader {
				joined.WriteString(part)
			}
		}
		if size > singlePromptBytes {
			t.Errorf("a prompt has %d bytes", size)
		}
	}
	if joined.String() != input.String() {
		t.Fatal("the parts do not add up to the input")
	}
}

func TestSplitPromptBlocksKeepsCharactersAndImages(t *testing.T) {
	image := PromptBlock{Type: "image", MimeType: "image/png", Data: "AAAA"}
	parts := splitPromptBlocks([]PromptBlock{{Type: "text", Text: strings.Repeat("汉", 100_000)}, image, {Type: "text", Text: "question"}})
	images := 0
	for _, part := range parts {
		for _, b := range part {
			if !utf8.ValidString(b.Text) {
				t.Fatal("a character was cut in half")
			}
			if b.Type == "image" {
				images++
			}
		}
	}
	last := parts[len(parts)-1]
	if len(parts) != 2 || images != 1 || last[len(last)-1].Text != "question" {
		t.Fatalf("unexpected split: %d parts, %d images", len(parts), images)
	}
	if got := splitPromptBlocks([]PromptBlock{{Type: "text", Text: strings.Repeat("a", singlePromptBytes)}}); len(got) != 1 {
		t.Fatalf("input at the limit was split into %d", len(got))
	}
}

func TestContextBudget(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	_, _, err := p.run(p.input(strings.Repeat("abcd", 1_000_000)))
	wantACPError(t, err, 400, "")
	if p.HasActiveWorker(1) {
		t.Fatal("an oversized request started a worker")
	}
}

func TestModelIsNeverSubstituted(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	in := p.input("MODE:echo hi")
	for model, want := range map[string]string{
		"gemini-4-neon":         "gemini-4-neon-high",
		"gemini-4-neon-low":     "gemini-4-neon-low",
		"gemini-4-neon-medium":  "gemini-4-neon-low",
		"gemini-2-5-flash":      "gemini-2.5-flash",
		"gemini-2.5-flash-high": "gemini-2.5-flash",
	} {
		in.Model = model
		if _, res, err := p.run(in); err != nil || res.ModelVersion != want {
			t.Errorf("%s: got %+v, %v; want %s", model, res, err, want)
		}
	}
	answered := len(p.calls("session/prompt"))
	in.Model = "claude-opus-9"
	_, _, err := p.run(in)
	wantACPError(t, err, 404, "")
	in.Model = "broken-model"
	_, _, err = p.run(in)
	wantACPError(t, err, 502, "")
	if len(p.calls("session/prompt")) != answered {
		t.Fatal("a prompt was sent although the model could not be selected")
	}
	if opened, closed := len(p.calls("session/new")), len(p.calls("session/close")); opened != closed {
		t.Fatalf("%d sessions opened, %d closed", opened, closed)
	}
}

func TestSilentStreamAndBuiltinToolEndTheTurn(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{StreamIdleTimeout: 500 * time.Millisecond})
	_, _, err := p.run(p.input("MODE:silent"))
	wantACPError(t, err, 504, "")
	start := time.Now()
	_, _, err = p.run(p.input("MODE:tool"))
	wantACPError(t, err, 502, "")
	if time.Since(start) > 400*time.Millisecond {
		t.Error("the first built-in tool call must abort the turn at once")
	}
	if n := len(p.calls("session/cancel")); n != 2 {
		t.Errorf("want both turns canceled in agy, got %d", n)
	}
}

func TestStringRequestIDIsAnswered(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	if text, _, err := p.run(p.input("MODE:stringid")); err != nil || text != "answered" {
		t.Fatalf("got %q, %v", text, err)
	}
}

func TestEmptyAndBrokenAnswersAreNotSuccess(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	if text, _, err := p.run(p.input("MODE:thinkonly")); err != nil || text != "after the reminder" {
		t.Fatalf("one reminder should rescue a thought-only turn: %q %v", text, err)
	}
	p.setFlag("stay_silent")
	before := len(p.calls("session/prompt"))
	_, _, err := p.run(p.input("MODE:never"))
	wantACPError(t, err, 502, "")
	if n := len(p.calls("session/prompt")) - before; n != 2 {
		t.Fatalf("want exactly one reminder, got %d prompts", n)
	}
	in := p.input("MODE:unclosed")
	in.Request["tools"] = []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "get_weather"}}}}
	_, _, err = p.run(in)
	wantACPError(t, err, 502, "")
}

func TestReportedUsageWins(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	_, res, err := p.run(p.input("MODE:echo hi\n" + strings.Repeat("padding ", 100)))
	if err != nil || res.Usage.PromptTokens != 9 || res.Usage.CachedTokens != 2 || res.Usage.CandidatesTokens != 5 {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestAttachments(t *testing.T) {
	t.Parallel()
	part := func(kind, mime, data string) map[string]any {
		return map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{
			map[string]any{kind: map[string]any{"mimeType": mime, "data": data}},
		}}}}
	}
	code := base64.StdEncoding.EncodeToString([]byte(`{"k":"值"}`))
	for _, tc := range []struct{ kind, mime, data, bad string }{
		{"inlineData", "image/png", "AAAA", ""},
		{"inline_data", "application/json; charset=utf-8", code, ""},
		{"inlineData", "text/x-go", code, ""},
		{"inlineData", "application/pdf", "AAAA", "application/pdf"},
		{"inline_data", "audio/mp3", "AAAA", "audio/mp3"},
		{"inlineData", "video/mp4", "AAAA", "video/mp4"},
		{"inlineData", "text/plain", "%%%", "text/plain"},
		{"fileData", "image/png", "", "image/png"},
		{"file_data", "", "", "fileData"},
	} {
		if got, bad := InspectUnsupportedACPMedia(part(tc.kind, tc.mime, tc.data)); got != tc.bad || bad != (tc.bad != "") {
			t.Errorf("%s %s: got %q %v", tc.kind, tc.mime, got, bad)
		}
	}
	blocks := BuildPromptFromGeminiRequest(part("inlineData", "application/json", code)).Blocks
	if !strings.Contains(blocks[0].Text, `{"k":"值"}`) {
		t.Fatalf("text attachment is missing: %+v", blocks)
	}
	p := newFakePool(t, PoolConfig{})
	in := p.input("")
	in.Request = part("inlineData", "application/pdf", "AAAA")
	_, _, err := p.run(in)
	wantACPError(t, err, 400, "")
}

func TestToolBridgeAliasesAllowListAndSchema(t *testing.T) {
	req := textRequest("go")
	req["contents"] = append(req["contents"].([]any), map[string]any{"role": "model", "parts": []any{
		map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{}}},
	}})
	req["tools"] = []any{map[string]any{"functionDeclarations": []any{
		map[string]any{"name": "read_file"}, map[string]any{"name": "ext_tool_read_file"}, map[string]any{"name": "other"},
	}}}
	req["toolConfig"] = map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY", "allowedFunctionNames": []any{"read_file"}}}
	req["generationConfig"] = map[string]any{"responseSchema": map[string]any{"type": "OBJECT", "title": "Answer"}}
	prepared := BuildPromptFromGeminiRequest(req)
	text := prepared.Blocks[0].Text
	wire := prepared.ClientTools[0].Name
	if len(prepared.ClientTools) != 1 || wire == "read_file" || wire == "ext_tool_read_file" {
		t.Fatalf("unexpected tools: %+v", prepared.ClientTools)
	}
	for _, want := range []string{`call the action "` + wire + `"`, `"name":"` + wire + `"`, `"title":"Answer"`} {
		if !strings.Contains(text, want) {
			t.Errorf("prompt lacks %s", want)
		}
	}
	if strings.Contains(text, `"other"`) {
		t.Error("a tool that is not allowed was offered")
	}
	calls := prepared.aliases.restore([]ToolCall{{Name: wire}, {Name: "read_file"}, {Name: "ext_tool_read_file"}})
	if calls[0].Name != "read_file" || calls[1].Name != "read_file" || calls[2].Name != "ext_tool_read_file" {
		t.Fatalf("names were not restored: %+v", calls)
	}
}
