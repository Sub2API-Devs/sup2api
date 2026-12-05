package convert

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// goldenRequired are the samples every pair must have (CONVERT-MATRIX
// §10.1), with what each must contain beyond the request side.
var goldenRequired = []struct {
	name     string
	upstream string // "": none needed; "any", "sse", or "both" (json and sse)
}{
	{"text_basic", "both"},
	{"image_input", ""},
	{"tools_call", "sse"},
	{"tool_roundtrip", ""},
	{"reasoning", "any"},
	{"finish_length", "any"},
	{"usage_cache", "any"},
	{"error_midstream", "sse"},
	{"lossy", ""},
	{"impossible", ""},
}

// goldenImagesRequired are the samples of the image pairs (CONVERT-MATRIX
// §9.9): the image API has no conversation, tools or reasoning to sample.
var goldenImagesRequired = []struct {
	name     string
	upstream string
}{
	{"text_basic", "both"},
	{"no_instructions", ""},
	{"two_images", "any"},
	{"partial_image", "sse"},
	{"no_image", "both"},
	{"image_failed", "both"},
	{"image_and_failed", "both"},
	{"no_usage", "any"},
	{"error_event", "sse"},
	{"error_midstream", "sse"},
	{"lossy", ""},
	{"impossible", ""},
}

// goldenCountRequired are the samples of the token count pairs: a count
// has no reply to stream, no reasoning, finish or usage of its own.
var goldenCountRequired = []struct {
	name     string
	upstream string
}{
	{"text_basic", "any"},
	{"tools", "any"},
	{"image_input", ""},
	{"lossy", ""},
	{"impossible", ""},
}

// countPair reports a token count pair.
func countPair(p PairInfo) bool { return strings.HasSuffix(p.From, ".count_tokens") }

// goldenEmbedRequired are the samples of the embedding pairs (req_embed.go):
// every pair's, and those of the client protocols that say more.
var (
	goldenEmbedRequired = map[string]string{"text_basic": "any", "dimensions": "", "lossy": "", "impossible": ""}
	goldenEmbedClient   = map[string]map[string]string{
		// float_precision pins how a vector's numbers are written back.
		"openai.embeddings":  {"batch": "any", "base64": "any", "float_precision": "any"},
		"gemini.embed":       {"multi_part": "any", "float_precision": "any"},
		"gemini.batch_embed": {"batch": "any"},
	}
)

// embedPair reports a pair of the embedding task.
func embedPair(p PairInfo) bool {
	in, ok := canon.Builtin(p.From)
	return ok && in.Task == canon.TaskEmbed
}

// imagePair reports an image pair (imagesResponses).
func imagePair(p PairInfo) bool { return p.From == protocolImages || p.From == protocolImagesEdit }

// goldenNormalized are the samples of the normalize rules (normalize.go),
// required of every pair that goes through the IR: the request side of a
// conversation an upstream would reject as the client sent it.
var goldenNormalized = []string{"req_orphan_result", "req_unanswered_call", "req_prefill"}

// throughIR reports a converter assembled from the sides of two protocols,
// not a hand-written one.
func throughIR(c Converter) bool { _, ok := c.(*pairConverter); return ok }

// goldenSpecs lists the required samples of a pair: pairs to Anthropic
// also need max_tokens_default and thinking_tool_loop, conversation pairs
// through the IR the samples of the normalize rules.
func goldenSpecs(p PairInfo) map[string]string {
	out := map[string]string{}
	if embedPair(p) {
		maps.Copy(out, goldenEmbedRequired)
		maps.Copy(out, goldenEmbedClient[p.From])
		return out
	}
	required := goldenRequired
	if imagePair(p) {
		required = goldenImagesRequired
	}
	if countPair(p) {
		// The normalize rules are those of the generation protocols,
		// sampled with them.
		for _, c := range goldenCountRequired {
			out[c.name] = c.upstream
		}
		return out
	}
	for _, c := range required {
		// Only the Responses image tool streams partial images.
		if c.name == "partial_image" && p.To != protocolResponses {
			continue
		}
		out[c.name] = c.upstream
	}
	if p.To == "anthropic.messages" {
		out["max_tokens_default"], out["thinking_tool_loop"] = "", ""
	}
	if c, _ := Default().Resolve(p.From, p.To); throughIR(c) && !imagePair(p) {
		for _, name := range goldenNormalized {
			out[name] = ""
		}
	}
	return out
}

func TestGoldenCoverage(t *testing.T) {
	known := map[string]bool{}
	for _, p := range Default().Pairs() {
		pair := p.From + "~" + p.To
		known[pair] = true
		if p.From == ProtocolResponsesWS {
			// A WebSocket turn converts with the Responses inbound side
			// (or passes through to HTTP Responses): the samples of
			// openai.responses cover it; responses_ws_test.go checks what
			// is its own.
			continue
		}
		if c, _ := Default().Resolve(p.From, p.To); IsForm(c) {
			// A form conversion passes the request and the reply as they
			// are (form_test.go); the gateway reshapes the reply.
			continue
		}
		for name, up := range goldenSpecs(p) {
			dir := filepath.Join("testdata", "golden", pair, name)
			for _, problem := range caseProblems(t, dir, name, up, lossyCategories(p)) {
				t.Errorf("%s/%s: %s", pair, name, problem)
			}
		}
	}
	dirs, _ := filepath.Glob(filepath.Join("testdata", "golden", "*"))
	for _, dir := range dirs {
		if !known[filepath.Base(dir)] {
			t.Errorf("%s: no such converter pair", dir)
		}
	}
}

// TestGoldenExclusiveWants checks that no sample expects both a rejection
// and an upstream request: want.request_error.txt replaces want.request.json
// and want.losses.json.
func TestGoldenExclusiveWants(t *testing.T) {
	dirs, _ := filepath.Glob(filepath.Join("testdata", "golden", "*~*", "*"))
	for _, dir := range dirs {
		has := func(f string) bool { return fileExists(filepath.Join(dir, f)) }
		if !has("want.request_error.txt") {
			continue
		}
		for _, f := range []string{"want.request.json", "want.losses.json"} {
			if has(f) {
				t.Errorf("%s: want.request_error.txt and %s both present", dir, f)
			}
		}
	}
}

// caseProblems lists what a required sample lacks.
func caseProblems(t *testing.T, dir, name, upstream string, lossy []LossCategory) []string {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return []string{"missing"}
	}
	has := func(f string) bool { return fileExists(filepath.Join(dir, f)) }
	var out []string
	if !has("in.request.json") {
		out = append(out, "no in.request.json")
	}
	switch {
	case name == "impossible":
		if !has("want.request_error.txt") {
			out = append(out, "no want.request_error.txt")
		}
		return out
	case !has("want.request.json") || !has("want.losses.json"):
		out = append(out, "no want.request.json or want.losses.json")
	}
	var js, sse bool
	for _, up := range loadCase(t, dir).upstreams(t, dir) {
		js = js || strings.HasSuffix(up, ".json")
		sse = sse || strings.HasSuffix(up, ".sse")
	}
	switch {
	case upstream == "any" && !js && !sse,
		upstream == "sse" && !sse,
		upstream == "both" && !(js && sse):
		out = append(out, "needs upstream reply: "+upstream)
	}
	if name == "lossy" {
		out = append(out, lossyProblems(dir, lossy)...)
	}
	return out
}

// lossyCategories are the loss categories the lossy sample of a pair must
// show: every one, but only other for an image an embedding or a count pair (their
// requests have no tools, reasoning or input images to lose; what a count
// request can lose of them is sampled by its generation pair).
func lossyCategories(p PairInfo) []LossCategory {
	if imagePair(p) || embedPair(p) || countPair(p) {
		return []LossCategory{LossOther}
	}
	return []LossCategory{LossTool, LossReasoning, LossImage, LossOther}
}

// lossyProblems checks the lossy sample loses something of each category.
func lossyProblems(dir string, categories []LossCategory) []string {
	got := map[LossCategory][]string{}
	for _, f := range []string{"want.losses.json", "want.response_losses.json"} {
		var m map[LossCategory][]string
		if raw, err := os.ReadFile(filepath.Join(dir, f)); err == nil && json.Unmarshal(raw, &m) == nil {
			for c, paths := range m {
				got[c] = append(got[c], paths...)
			}
		}
	}
	var out []string
	for _, c := range categories {
		if len(got[c]) == 0 {
			out = append(out, "lossy loses nothing of category "+string(c))
		}
	}
	return out
}
