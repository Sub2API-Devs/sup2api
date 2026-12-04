package convert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// The conformance tests are the protocol-neutral baseline of the conversion
// layer: where the golden samples (golden_test.go) pin the exact bytes of
// each pair, these state what must hold for every pair, whatever the
// implementation, so that a rewrite of the layer can be checked against
// them.
//
// testdata/conformance/requests/<scenario>/ holds one conversation in each
// client protocol (openai.chat.json, openai.responses.json,
// anthropic.messages.json, gemini.json for both Gemini protocols; a protocol
// that cannot express the scenario has no file) and scenario.json:
//
//	{"note": "...",
//	 "contains": ["a text of the conversation", "a tool name", ...],
//	 "losses":  [{"pair": "<from>~<to> glob", "want": ["tool", ...]}, ...],
//	 "rejects": [{"pair": "...", "reason": "..."}],
//	 "known_gaps": [{"pair": "...", "check": "validate", "rules": ["gemini_last_user"], "reason": "...", "lifts": "..."},
//	                {"pair": "...", "check": "losses", "today": ["reasoning"], "reason": "...", "lifts": "..."},
//	                {"pair": "...", "check": "contains", "missing": ["a text"], "reason": "...", "lifts": "..."}]}
//
// TestConformanceRequests converts every scenario over every pair of
// Default() that carries a conversation, not streamed and streamed, and
// asserts:
//
//  1. the upstream request passes the rule validator of the target protocol
//     (validate_test.go);
//  2. the categories of the request losses are those of the "losses" table
//     (the last entry matching the pair counts);
//  3. every string of "contains" is in the upstream request, within one of
//     its string values: a conversion must not drop what the client said
//     without a word, and the golden samples, rewritten with the code,
//     would not tell.
//
// testdata/conformance/replies/<reply>/ holds one model reply as each
// upstream protocol sends it (<protocol>.response.json and
// <protocol>.stream.sse; gemini.response.json is gemini.generate's reply and
// gemini.stream.sse gemini.stream_generate's) and reply.json with what the
// reply says ("want": text, reasoning, tool_calls, finish, usage).
// TestConformanceReplies converts each of them for every client protocol
// and asserts that the client reply says the same.
//
// A known gap is a check that fails today. It names the pairs, what fails
// (the validator rules violated, the loss categories reported instead, the
// strings missing, the reply fields that differ), why, and the step expected
// to lift it. The
// tests hold today's behaviour to exactly that: a gap that no longer fails
// is an error, as is a failure no gap covers, a gap of an unknown check and a
// gap matching no pair. Lifting a gap means deleting its entry.

const conformanceDir = "testdata/conformance"

// conformanceClients are the client protocols of a conversation and the
// input file of each.
var conformanceClients = map[string]string{
	"openai.chat": "openai.chat", "openai.responses": "openai.responses", "anthropic.messages": "anthropic.messages",
	"gemini.generate": "gemini", "gemini.stream_generate": "gemini",
}

// confTask is the conformance suite of one task (canon.Task): its scenarios
// and replies, and the protocols they are written in. The pairs of a task
// are the pairs of the default registry between its protocols whose
// upstream side is of the task.
type confTask struct {
	task canon.Task
	// dir holds requests/<scenario>/ and replies/<reply>/ as described
	// above.
	dir string
	// clients are the protocols of the task and the input file of each.
	clients map[string]string
	// apart reports two protocols of the task that do not convert into
	// each other (one API, an upstream without an outbound side).
	apart func(from, to string) bool
	// streams: the task's requests stream (each pair runs in both modes).
	streams bool
	// minInputs is how many protocols a scenario must be written in.
	minInputs int
}

// conformanceTasks are the suites by task: a task with protocols that
// convert adds its own.
var conformanceTasks = []confTask{
	{task: canon.TaskGenerate, dir: conformanceDir, clients: conformanceClients, streams: true, minInputs: 3,
		apart: func(from, to string) bool {
			return canon.PlatformOf(from) == "gemini" && canon.PlatformOf(to) == "gemini"
		}},
	// gemini.embed is a client protocol only: an embedding request to
	// Gemini goes to batchEmbedContents.
	{task: canon.TaskEmbed, dir: filepath.Join(conformanceDir, "embed"), minInputs: 2,
		clients: map[string]string{"openai.embeddings": "openai.embeddings", "gemini.embed": "gemini.embed", "gemini.batch_embed": "gemini.batch_embed"},
		apart: func(from, to string) bool {
			return to == "gemini.embed" || canon.PlatformOf(from) == "gemini" && canon.PlatformOf(to) == "gemini"
		}},
}

// modes are the stream modes a pair of the task runs in.
func (ct confTask) modes(from, to string) []bool {
	if !ct.streams {
		return []bool{false}
	}
	return streamModes(from, to)
}

// name is the prefix of the task's subtests: none for a conversation.
func (ct confTask) name(rest string) string {
	if ct.task == canon.TaskGenerate {
		return rest
	}
	return ct.task.String() + "/" + rest
}

// conformanceUpstreamModel is the model a request goes upstream with, by
// the platform of the upstream protocol.
var conformanceUpstreamModel = map[string]string{"openai": "gpt-5", "anthropic": "claude-sonnet-4-5", "gemini": "gemini-2.5-flash"}

type confGap struct {
	Pair  string `json:"pair"`
	Check string `json:"check"` // validate | losses | contains (requests); reply (replies)
	// Rules are the validator rules violated today (check validate).
	Rules []string `json:"rules"`
	// Today are the loss categories reported today (check losses).
	Today []string `json:"today"`
	// Missing are the strings of "contains" the upstream request lacks
	// today (check contains).
	Missing []string `json:"missing"`
	// Fields are the reply fields that differ today (check reply), in the
	// form "<json|stream>:<field>".
	Fields []string `json:"fields"`
	Reason string   `json:"reason"`
	Lifts  string   `json:"lifts"`
}

type confScenario struct {
	Note string `json:"note"`
	// Contains are strings every upstream request of the scenario carries.
	Contains []string `json:"contains"`
	Losses   []struct {
		Pair string   `json:"pair"`
		Want []string `json:"want"`
	} `json:"losses"`
	Rejects []struct {
		Pair   string `json:"pair"`
		Reason string `json:"reason"`
	} `json:"rejects"`
	Gaps []confGap `json:"known_gaps"`
}

type confReply struct {
	Note string    `json:"note"`
	Want replySem  `json:"want"`
	Gaps []confGap `json:"known_gaps"`
}

// pairs lists the pairs of reg between the task's protocols whose upstream
// side is of the task (the image pairs are of none).
func (ct confTask) pairs(reg *Registry) []PairInfo {
	var out []PairInfo
	for _, p := range reg.Pairs() {
		if to, ok := canon.Builtin(p.To); ok && to.Task == ct.task && ct.clients[p.From] != "" && ct.clients[p.To] != "" {
			out = append(out, p)
		}
	}
	return out
}

// streamModes are the stream modes a pair is run in: a Gemini protocol on
// either side fixes it, any other pair runs in both.
func streamModes(from, to string) []bool {
	var out []bool
	for _, stream := range []bool{false, true} {
		fixed := func(p string) bool {
			return p == "gemini.generate" && stream || p == "gemini.stream_generate" && !stream
		}
		if !fixed(from) && !fixed(to) {
			out = append(out, stream)
		}
	}
	return out
}

func pairMatches(t *testing.T, pattern, from, to string) bool {
	t.Helper()
	ok, err := path.Match(pattern, from+"~"+to)
	if err != nil {
		t.Fatalf("pair pattern %q: %v", pattern, err)
	}
	return ok
}

// gapsFor returns what the known gaps of one check allow for a pair: the
// union of their Rules, Today or Fields, and whether any gap matched.
func gapsFor(t *testing.T, gaps []confGap, check, from, to string) (allowed []string, any bool) {
	t.Helper()
	for _, g := range gaps {
		if g.Check != check || !pairMatches(t, g.Pair, from, to) {
			continue
		}
		if g.Reason == "" || g.Lifts == "" {
			t.Errorf("known gap %s %s: reason and lifts are required", g.Check, g.Pair)
		}
		any = true
		allowed = append(allowed, g.Rules...)
		allowed = append(allowed, g.Today...)
		allowed = append(allowed, g.Missing...)
		allowed = append(allowed, g.Fields...)
	}
	slices.Sort(allowed)
	return slices.Compact(allowed), any
}

// checkGaps fails for a known gap whose check is not one of checks, and for
// one no pair of pairs matches: an entry that can never fail, or never
// apply, is left over from something else.
func checkGaps(t *testing.T, where string, gaps []confGap, pairs []PairInfo, checks ...string) {
	t.Helper()
	for _, g := range gaps {
		if !slices.Contains(checks, g.Check) {
			t.Errorf("%s: known gap %s: check %q, want one of %v", where, g.Pair, g.Check, checks)
		}
		if !slices.ContainsFunc(pairs, func(p PairInfo) bool { return pairMatches(t, g.Pair, p.From, p.To) }) {
			t.Errorf("%s: known gap %s %s matches no pair", where, g.Check, g.Pair)
		}
	}
}

// stringValues joins every string value of a JSON document, each on a line
// of its own; a string that is itself JSON (tool arguments) is searched as
// it stands.
func stringValues(body []byte) string {
	var v any
	_ = json.Unmarshal(body, &v)
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			b.WriteString(x + "\n")
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return b.String()
}

func conformanceOptions(from, to string, stream bool) Options {
	return Options{Ctx: context.Background(), Model: "client-model", UpstreamModel: conformanceUpstreamModel[canon.PlatformOf(to)], Stream: stream}
}

// clientRequest loads the scenario's input for a client protocol and sets
// its stream mode (Gemini's comes from the endpoint). A streaming chat
// client asks for usage, as the reply checks compare it.
func (ct confTask) clientRequest(t *testing.T, scenario, from string, stream bool) ([]byte, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(ct.dir, "requests", scenario, ct.clients[from]+".json"))
	if err != nil {
		return nil, false
	}
	if canon.PlatformOf(from) == "gemini" || !stream {
		return raw, true
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("%s/%s: %v", scenario, from, err)
	}
	body["stream"] = true
	if from == "openai.chat" {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	out, _ := json.Marshal(body)
	return out, true
}

func subDirs(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

func loadJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(mustRead(t, path)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func lossCategories(ls []Loss) []string {
	out := []string{}
	for _, l := range ls {
		if !strings.HasPrefix(l.Path, "response.") {
			out = append(out, string(l.Category))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func violatedRules(lines []string) []string {
	out := []string{}
	for _, line := range lines {
		rule, _, _ := strings.Cut(line, ":")
		out = append(out, rule)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestConformanceRequests(t *testing.T) {
	reg := Default()
	for _, ct := range conformanceTasks {
		ct.requests(t, reg)
	}
}

func (ct confTask) requests(t *testing.T, reg *Registry) {
	pairs := ct.pairs(reg)
	// Every protocol of the task reaches every other, but for those of one
	// API.
	for from := range ct.clients {
		for to := range ct.clients {
			if from == to || ct.apart(from, to) {
				continue
			}
			if !slices.ContainsFunc(pairs, func(p PairInfo) bool { return p.From == from && p.To == to }) {
				t.Errorf("the default registry does not convert %s -> %s", from, to)
			}
		}
	}
	inputs := slices.Compact(slices.Sorted(maps.Values(ct.clients)))
	for _, name := range subDirs(t, filepath.Join(ct.dir, "requests")) {
		dir := filepath.Join(ct.dir, "requests", name)
		var sc confScenario
		loadJSONFile(t, filepath.Join(dir, "scenario.json"), &sc)
		files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
		for _, f := range files {
			if base := strings.TrimSuffix(filepath.Base(f), ".json"); base != "scenario" && !slices.Contains(inputs, base) {
				t.Errorf("%s: not the input of a client protocol", f)
			}
		}
		if least := min(ct.minInputs, len(inputs)); len(files) < least+1 {
			t.Errorf("%s: inputs for fewer than %d client protocols", name, least)
		}
		if len(sc.Contains) == 0 {
			t.Errorf("%s: scenario.json names no string the upstream request must contain", name)
		}
		checkGaps(t, name, sc.Gaps, slices.DeleteFunc(slices.Clone(pairs), func(p PairInfo) bool {
			return !fileExists(filepath.Join(dir, ct.clients[p.From]+".json"))
		}), "validate", "losses", "contains")
		for _, p := range pairs {
			for _, stream := range ct.modes(p.From, p.To) {
				in, ok := ct.clientRequest(t, name, p.From, stream)
				if !ok {
					continue
				}
				mode := map[bool]string{false: "json", true: "stream"}[stream]
				t.Run(ct.name(fmt.Sprintf("%s/%s~%s/%s", name, p.From, p.To, mode)), func(t *testing.T) {
					checkRequest(t, reg, sc, p, in, stream)
				})
			}
		}
	}
}

func checkRequest(t *testing.T, reg *Registry, sc confScenario, p PairInfo, in []byte, stream bool) {
	conv, _ := reg.Resolve(p.From, p.To)
	bound, out, err := conv.Prepare(in, conformanceOptions(p.From, p.To, stream))
	rejected := false
	for _, r := range sc.Rejects {
		rejected = rejected || pairMatches(t, r.Pair, p.From, p.To)
	}
	if err != nil {
		var re *RequestError
		if !errors.As(err, &re) {
			t.Fatalf("Prepare failed without RequestError: %v", err)
		}
		if !rejected {
			t.Fatalf("request rejected: %v", err)
		}
		return
	}
	if rejected {
		t.Fatalf("request converted, the scenario expects a rejection")
	}

	// 1. The upstream request follows the rules of its protocol.
	lines := validateUpstream(p.To, out)
	if p.To != "gemini.generate" && p.To != "gemini.stream_generate" {
		var body map[string]any
		_ = json.Unmarshal(out, &body)
		if (body["stream"] == true) != stream {
			lines = append(lines, fmt.Sprintf("stream: upstream stream is %v for a client stream %v", body["stream"], stream))
		}
	}
	rules := violatedRules(lines)
	allowed, _ := gapsFor(t, sc.Gaps, "validate", p.From, p.To)
	if !slices.Equal(rules, allowed) {
		t.Errorf("rules violated: %v, known gaps allow exactly %v\n%s\nupstream request:\n%s", rules, allowed, strings.Join(lines, "\n"), normalizeJSON(out))
	}

	// 2. The loss categories are the expected ones.
	var want []string
	found := false
	for _, e := range sc.Losses {
		if pairMatches(t, e.Pair, p.From, p.To) {
			want, found = e.Want, true
		}
	}
	if !found {
		t.Fatalf("scenario.json losses has no entry for this pair")
	}
	want = slices.Clone(want)
	slices.Sort(want)
	got := lossCategories(Losses(bound))
	today, gap := gapsFor(t, sc.Gaps, "losses", p.From, p.To)
	switch {
	case gap && slices.Equal(got, want):
		t.Errorf("loss categories %v are the expected ones: the known gap is lifted, remove it", got)
	case gap && !slices.Equal(got, today):
		t.Errorf("loss categories %v, the known gap pins %v (expected once lifted: %v)\n%s", got, today, want, lossJSON(Losses(bound), false))
	case !gap && !slices.Equal(got, want):
		t.Errorf("loss categories %v, want %v\n%s", got, want, lossJSON(Losses(bound), false))
	}

	// 3. What the client said is in the upstream request.
	said := stringValues(out)
	missing := []string{}
	for _, s := range sc.Contains {
		if !strings.Contains(said, s) {
			missing = append(missing, s)
		}
	}
	slices.Sort(missing)
	if allowed, _ := gapsFor(t, sc.Gaps, "contains", p.From, p.To); !slices.Equal(missing, allowed) {
		t.Errorf("missing from the upstream request: %q, known gaps allow exactly %q\nupstream request:\n%s", missing, allowed, normalizeJSON(out))
	}
}

// ---- replies ----

// replySem is what a model reply says, whatever the protocol.
type replySem struct {
	Text      string      `json:"text"`
	Reasoning string      `json:"reasoning"`
	Calls     []replyCall `json:"tool_calls"`
	// Finish is stop, tool, length or filter.
	Finish string     `json:"finish"`
	Usage  replyUsage `json:"usage"`
	// Vectors are the embeddings of an embedding reply, by input.
	Vectors [][]float32 `json:"vectors"`
}

type replyCall struct {
	Name string `json:"name"`
	// Arguments is the JSON value of the arguments.
	Arguments any `json:"arguments"`
}

// replyUsage counts tokens in OpenAI terms (IR v1 §B.4): Input includes the
// cached tokens, Output the reasoning tokens.
type replyUsage struct {
	Input     int64 `json:"input"`
	CacheRead int64 `json:"cache_read"`
	Output    int64 `json:"output"`
}

// diff lists the fields in which got differs from want.
func (want replySem) diff(got replySem) []string {
	var out []string
	add := func(field string, same bool) {
		if !same {
			out = append(out, field)
		}
	}
	add("text", got.Text == want.Text)
	add("reasoning", got.Reasoning == want.Reasoning)
	a, _ := json.Marshal(got.Calls)
	b, _ := json.Marshal(want.Calls)
	add("tool_calls", len(got.Calls) == len(want.Calls) && (len(want.Calls) == 0 || bytes.Equal(a, b)))
	add("finish", got.Finish == want.Finish)
	add("usage", got.Usage == want.Usage)
	v, _ := json.Marshal(got.Vectors)
	w, _ := json.Marshal(want.Vectors)
	add("vectors", bytes.Equal(v, w))
	return out
}

func TestConformanceReplies(t *testing.T) {
	reg := Default()
	for _, ct := range conformanceTasks {
		ct.replies(t, reg)
	}
}

// replies checks the replies of the task; the request of each is the
// task's "text" scenario.
func (ct confTask) replies(t *testing.T, reg *Registry) {
	pairs := ct.pairs(reg)
	for _, name := range subDirs(t, filepath.Join(ct.dir, "replies")) {
		dir := filepath.Join(ct.dir, "replies", name)
		var rp confReply
		loadJSONFile(t, filepath.Join(dir, "reply.json"), &rp)
		checkGaps(t, name, rp.Gaps, pairs, "reply")
		for _, p := range pairs {
			t.Run(ct.name(fmt.Sprintf("%s/%s~%s", name, p.From, p.To)), func(t *testing.T) {
				var differs []string
				for _, stream := range ct.modes(p.From, p.To) {
					mode, file := "json", ".response.json"
					if stream {
						mode, file = "stream", ".stream.sse"
					}
					upstream := mustRead(t, filepath.Join(dir, ct.clients[p.To]+file))
					in, ok := ct.clientRequest(t, "text", p.From, stream)
					if !ok {
						t.Fatalf("no text request for %s", p.From)
					}
					conv, _ := reg.Resolve(p.From, p.To)
					bound, _, err := conv.Prepare(in, conformanceOptions(p.From, p.To, stream))
					if err != nil {
						t.Fatal(err)
					}
					var got replySem
					if stream {
						out, err := runStream(bound, parseSSE(upstream))
						if err != nil {
							t.Fatalf("stream: %v", err)
						}
						if got, err = readClientStream(p.From, parseSSE(out)); err != nil {
							t.Fatalf("client stream: %v\n%s", err, out)
						}
					} else {
						out, err := bound.Response(upstream)
						if err != nil {
							t.Fatalf("response: %v", err)
						}
						if got, err = readClientJSON(p.From, out); err != nil {
							t.Fatalf("client response: %v\n%s", err, out)
						}
					}
					for _, f := range rp.Want.diff(got) {
						differs = append(differs, mode+":"+f)
						t.Logf("%s %s differs:\n got  %+v\n want %+v", mode, f, got, rp.Want)
					}
				}
				slices.Sort(differs)
				allowed, _ := gapsFor(t, rp.Gaps, "reply", p.From, p.To)
				if !slices.Equal(differs, allowed) {
					t.Errorf("fields that differ: %v, known gaps allow exactly %v", differs, allowed)
				}
			})
		}
	}
}

// argsValue decodes tool call arguments given as a JSON string.
func argsValue(s string) any {
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		return "<invalid JSON> " + s
	}
	return v
}

// readClientJSON reads what a non-stream client reply says.
func readClientJSON(protocol string, body []byte) (replySem, error) {
	var s replySem
	switch protocol {
	case "openai.chat":
		var r struct {
			Choices []struct {
				Message      chatDeltaSem `json:"message"`
				FinishReason string       `json:"finish_reason"`
			} `json:"choices"`
			Usage *chatUsageSem `json:"usage"`
		}
		if err := json.Unmarshal(body, &r); err != nil {
			return s, err
		}
		if len(r.Choices) != 1 {
			return s, fmt.Errorf("%d choices", len(r.Choices))
		}
		acc := chatAcc{}
		acc.add(r.Choices[0].Message, true)
		s = acc.sem(r.Choices[0].FinishReason, r.Usage)
	case "openai.responses":
		var r responsesSem
		if err := json.Unmarshal(body, &r); err != nil {
			return s, err
		}
		s = r.sem()
	case "anthropic.messages":
		var r anthropicSem
		if err := json.Unmarshal(body, &r); err != nil {
			return s, err
		}
		for _, b := range r.Content {
			switch b.Type {
			case "text":
				s.Text += b.Text
			case "thinking":
				s.Reasoning += b.Thinking
			case "tool_use":
				s.Calls = append(s.Calls, replyCall{b.Name, argsValue(string(b.Input))})
			}
		}
		s.Finish = anthropicFinish(r.StopReason)
		s.Usage = r.Usage.sem()
	case "gemini.generate":
		var acc geminiAcc
		if err := acc.add(body); err != nil {
			return s, err
		}
		s = acc.sem()
	case "openai.embeddings":
		var r struct {
			Data []struct {
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
			Usage struct {
				PromptTokens int64 `json:"prompt_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(body, &r); err != nil {
			return s, err
		}
		for _, d := range r.Data {
			s.Vectors = append(s.Vectors, d.Embedding)
		}
		s.Usage.Input = r.Usage.PromptTokens
	case "gemini.embed", "gemini.batch_embed":
		var r struct {
			Embedding  *struct{ Values []float32 }  `json:"embedding"`
			Embeddings []struct{ Values []float32 } `json:"embeddings"`
			Usage      struct {
				PromptTokenCount int64 `json:"promptTokenCount"`
			} `json:"usageMetadata"`
		}
		if err := json.Unmarshal(body, &r); err != nil {
			return s, err
		}
		if r.Embedding != nil {
			s.Vectors = append(s.Vectors, r.Embedding.Values)
		}
		for _, e := range r.Embeddings {
			s.Vectors = append(s.Vectors, e.Values)
		}
		s.Usage.Input = r.Usage.PromptTokenCount
	default:
		return s, fmt.Errorf("no JSON reply for %s", protocol)
	}
	return s, nil
}

// readClientStream reads what a client stream says, and checks the stream
// ends the way its protocol ends a complete reply.
func readClientStream(protocol string, evs []Event) (replySem, error) {
	var s replySem
	if len(evs) == 0 {
		return s, errors.New("empty stream")
	}
	last := evs[len(evs)-1]
	switch protocol {
	case "openai.chat":
		if string(last.Data) != "[DONE]" {
			return s, errors.New("the stream does not end with [DONE]")
		}
		acc := chatAcc{}
		var finish string
		var usage *chatUsageSem
		for _, ev := range evs[:len(evs)-1] {
			var c struct {
				Choices []struct {
					Delta        chatDeltaSem `json:"delta"`
					FinishReason *string      `json:"finish_reason"`
				} `json:"choices"`
				Usage *chatUsageSem `json:"usage"`
			}
			if err := json.Unmarshal(ev.Data, &c); err != nil {
				return s, err
			}
			for _, ch := range c.Choices {
				acc.add(ch.Delta, false)
				if ch.FinishReason != nil {
					finish = *ch.FinishReason
				}
			}
			if c.Usage != nil {
				usage = c.Usage
			}
		}
		s = acc.sem(finish, usage)
	case "openai.responses":
		if last.Name != "response.completed" && last.Name != "response.incomplete" {
			return s, fmt.Errorf("the stream ends with %q", last.Name)
		}
		var done struct {
			Response responsesSem `json:"response"`
		}
		if err := json.Unmarshal(last.Data, &done); err != nil {
			return s, err
		}
		s = done.Response.sem()
		// The deltas say what the final response says.
		var text, reasoning, args strings.Builder
		for _, ev := range evs {
			var d struct {
				Delta string `json:"delta"`
			}
			_ = json.Unmarshal(ev.Data, &d)
			switch ev.Name {
			case "response.output_text.delta":
				text.WriteString(d.Delta)
			case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
				reasoning.WriteString(d.Delta)
			case "response.function_call_arguments.delta":
				args.WriteString(d.Delta)
			}
		}
		var wantArgs strings.Builder
		for _, it := range done.Response.Output {
			wantArgs.WriteString(it.Arguments)
		}
		if text.String() != s.Text || reasoning.String() != s.Reasoning || args.String() != wantArgs.String() {
			return s, fmt.Errorf("the deltas (text %q, reasoning %q, arguments %q) differ from the final response", text.String(), reasoning.String(), args.String())
		}
	case "anthropic.messages":
		if last.Name != "message_stop" {
			return s, fmt.Errorf("the stream ends with %q", last.Name)
		}
		var usage anthropicUsageSem
		args := map[int]*strings.Builder{}
		names := map[int]string{}
		var order []int
		open := -1
		for _, ev := range evs {
			var e struct {
				Type    string `json:"type"`
				Index   int    `json:"index"`
				Message struct {
					Usage anthropicUsageSem `json:"usage"`
				} `json:"message"`
				Block struct {
					Type, Name string
				} `json:"content_block"`
				Delta struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					PartialJSON string `json:"partial_json"`
					StopReason  string `json:"stop_reason"`
				} `json:"delta"`
				Usage *anthropicUsageSem `json:"usage"`
			}
			if err := json.Unmarshal(ev.Data, &e); err != nil {
				return s, err
			}
			switch e.Type {
			case "message_start":
				usage = e.Message.Usage
			case "content_block_start":
				if open >= 0 {
					return s, fmt.Errorf("block %d starts while block %d is open", e.Index, open)
				}
				open = e.Index
				if e.Block.Type == "tool_use" {
					args[e.Index], names[e.Index] = &strings.Builder{}, e.Block.Name
					order = append(order, e.Index)
				}
			case "content_block_delta":
				if e.Index != open {
					return s, fmt.Errorf("delta for block %d while block %d is open", e.Index, open)
				}
				s.Text += e.Delta.Text
				s.Reasoning += e.Delta.Thinking
				if e.Delta.Type == "input_json_delta" {
					args[e.Index].WriteString(e.Delta.PartialJSON)
				}
			case "content_block_stop":
				open = -1
			case "message_delta":
				s.Finish = anthropicFinish(e.Delta.StopReason)
				if e.Usage != nil {
					usage.merge(*e.Usage)
				}
			}
		}
		for _, i := range order {
			a := args[i].String()
			if a == "" {
				a = "{}"
			}
			s.Calls = append(s.Calls, replyCall{names[i], argsValue(a)})
		}
		s.Usage = usage.sem()
	case "gemini.stream_generate":
		var acc geminiAcc
		for _, ev := range evs {
			if err := acc.add(ev.Data); err != nil {
				return s, err
			}
		}
		s = acc.sem()
	default:
		return s, fmt.Errorf("no stream reply for %s", protocol)
	}
	return s, nil
}

type chatDeltaSem struct {
	Content          string `json:"content"`
	ReasoningContent string `json:"reasoning_content"`
	ToolCalls        []struct {
		Index    int `json:"index"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

type chatUsageSem struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	Details          struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// chatAcc accumulates a chat message from its deltas (or the one message
// of a JSON reply, whose tool calls have no index: they are numbered in
// order).
type chatAcc struct {
	text, reasoning strings.Builder
	names           []string
	args            []*strings.Builder
}

func (a *chatAcc) add(d chatDeltaSem, byPosition bool) {
	a.text.WriteString(d.Content)
	a.reasoning.WriteString(d.ReasoningContent)
	for i, tc := range d.ToolCalls {
		idx := tc.Index
		if byPosition {
			idx = i
		}
		for len(a.names) <= idx {
			a.names = append(a.names, "")
			a.args = append(a.args, &strings.Builder{})
		}
		if tc.Function.Name != "" {
			a.names[idx] = tc.Function.Name
		}
		a.args[idx].WriteString(tc.Function.Arguments)
	}
}

func (a *chatAcc) sem(finish string, usage *chatUsageSem) replySem {
	s := replySem{Text: a.text.String(), Reasoning: a.reasoning.String()}
	for i, n := range a.names {
		s.Calls = append(s.Calls, replyCall{n, argsValue(a.args[i].String())})
	}
	switch finish {
	case "stop":
		s.Finish = "stop"
	case "tool_calls", "function_call":
		s.Finish = "tool"
	case "length":
		s.Finish = "length"
	case "content_filter":
		s.Finish = "filter"
	default:
		s.Finish = "unknown:" + finish
	}
	if usage != nil {
		s.Usage = replyUsage{Input: usage.PromptTokens, CacheRead: usage.Details.CachedTokens, Output: usage.CompletionTokens}
	}
	return s
}

type responsesSem struct {
	Status     string `json:"status"`
	Incomplete *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Output []struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Summary []struct {
			Text string `json:"text"`
		} `json:"summary"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"output"`
	Usage struct {
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
		Details      struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	} `json:"usage"`
}

// sem reads a response object. Responses has no finish reason of its own
// for tool calls: a completed response with function calls stopped for
// them.
func (r responsesSem) sem() replySem {
	var s replySem
	for _, it := range r.Output {
		switch it.Type {
		case "message":
			for _, c := range it.Content {
				if c.Type == "output_text" {
					s.Text += c.Text
				}
			}
		case "reasoning":
			for _, c := range it.Summary {
				s.Reasoning += c.Text
			}
			for _, c := range it.Content {
				s.Reasoning += c.Text
			}
		case "function_call":
			s.Calls = append(s.Calls, replyCall{it.Name, argsValue(it.Arguments)})
		}
	}
	switch {
	case r.Status == "completed" && len(s.Calls) > 0:
		s.Finish = "tool"
	case r.Status == "completed":
		s.Finish = "stop"
	case r.Status == "incomplete" && r.Incomplete != nil && r.Incomplete.Reason == "max_output_tokens":
		s.Finish = "length"
	case r.Status == "incomplete" && r.Incomplete != nil && r.Incomplete.Reason == "content_filter":
		s.Finish = "filter"
	default:
		s.Finish = "unknown:" + r.Status
	}
	s.Usage = replyUsage{Input: r.Usage.InputTokens, CacheRead: r.Usage.Details.CachedTokens, Output: r.Usage.OutputTokens}
	return s
}

type anthropicSem struct {
	Content []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		Name     string          `json:"name"`
		Input    json.RawMessage `json:"input"`
	} `json:"content"`
	StopReason string            `json:"stop_reason"`
	Usage      anthropicUsageSem `json:"usage"`
}

type anthropicUsageSem struct {
	InputTokens   *int64 `json:"input_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
	CacheCreation *int64 `json:"cache_creation_input_tokens"`
	OutputTokens  *int64 `json:"output_tokens"`
}

// merge takes the counts a message_delta gives over those of message_start.
func (u *anthropicUsageSem) merge(d anthropicUsageSem) {
	for _, f := range []struct{ dst, src **int64 }{{&u.InputTokens, &d.InputTokens}, {&u.CacheRead, &d.CacheRead},
		{&u.CacheCreation, &d.CacheCreation}, {&u.OutputTokens, &d.OutputTokens}} {
		if *f.src != nil {
			*f.dst = *f.src
		}
	}
}

// sem converts to OpenAI terms: Anthropic's input_tokens exclude the cache.
func (u anthropicUsageSem) sem() replyUsage {
	n := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	return replyUsage{Input: n(u.InputTokens) + n(u.CacheRead) + n(u.CacheCreation), CacheRead: n(u.CacheRead), Output: n(u.OutputTokens)}
}

func anthropicFinish(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence", "pause_turn":
		return "stop"
	case "tool_use":
		return "tool"
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "refusal":
		return "filter"
	}
	return "unknown:" + reason
}

// geminiAcc accumulates a Gemini reply from its chunks (one for a JSON
// reply).
type geminiAcc struct {
	s      replySem
	finish string
}

func (a *geminiAcc) add(body []byte) error {
	var r struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text         *string `json:"text"`
					Thought      bool    `json:"thought"`
					FunctionCall *struct {
						Name string `json:"name"`
						Args any    `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		UsageMetadata *struct {
			Prompt     int64 `json:"promptTokenCount"`
			Candidates int64 `json:"candidatesTokenCount"`
			Thoughts   int64 `json:"thoughtsTokenCount"`
			Cached     int64 `json:"cachedContentTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return err
	}
	if len(r.Candidates) > 1 {
		return fmt.Errorf("%d candidates", len(r.Candidates))
	}
	for _, c := range r.Candidates {
		for _, p := range c.Content.Parts {
			switch {
			case p.FunctionCall != nil:
				args := p.FunctionCall.Args
				if args == nil {
					args = map[string]any{}
				}
				a.s.Calls = append(a.s.Calls, replyCall{p.FunctionCall.Name, args})
			case p.Text != nil && p.Thought:
				a.s.Reasoning += *p.Text
			case p.Text != nil:
				a.s.Text += *p.Text
			}
		}
		if c.FinishReason != "" {
			a.finish = c.FinishReason
		}
	}
	if u := r.UsageMetadata; u != nil {
		a.s.Usage = replyUsage{Input: u.Prompt, CacheRead: u.Cached, Output: u.Candidates + u.Thoughts}
	}
	return nil
}

// sem ends the reply. Gemini has no finish reason of its own for function
// calls: a reply that stopped with function calls stopped for them.
func (a *geminiAcc) sem() replySem {
	s := a.s
	switch a.finish {
	case "STOP":
		s.Finish = "stop"
		if len(s.Calls) > 0 {
			s.Finish = "tool"
		}
	case "MAX_TOKENS":
		s.Finish = "length"
	case "SAFETY", "RECITATION", "PROHIBITED_CONTENT", "BLOCKLIST", "SPII":
		s.Finish = "filter"
	default:
		s.Finish = "unknown:" + a.finish
	}
	return s
}
