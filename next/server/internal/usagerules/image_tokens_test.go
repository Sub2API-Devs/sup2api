package usagerules

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The two image fields are standard token fields: counted into Tokens, not
// filed as metrics, warned about when not a number, never negative.
func TestImageTokenFields(t *testing.T) {
	rules := manifest.UsageRules{Semantics: "inclusive", JSON: &manifest.UsageMap{Map: map[string]string{
		manifest.UsageInputTokens:       "usage.in",
		manifest.UsageImageInputTokens:  "usage.img_in",
		manifest.UsageImageOutputTokens: "usage.img_out",
	}}}
	u := New(rules)
	u.ApplyJSON([]byte(`{"usage":{"in":70,"img_in":40,"img_out":900}}`))
	if got, want := u.Tokens(), (core.UsageTokens{Input: 70, ImageInput: 40, ImageOutput: 900}); got != want {
		t.Fatalf("tokens = %+v, want %+v", got, want)
	}
	if len(u.Metrics) != 0 {
		t.Fatalf("image tokens filed as metrics: %v", u.Metrics)
	}

	logs := captureLogs(t)
	u = New(rules)
	u.ApplyJSON([]byte(`{"usage":{"img_in":"many","img_out":-5}}`))
	if got := u.Tokens(); got.ImageInput != 0 || got.ImageOutput != 0 {
		t.Fatalf("tokens = %+v", got)
	}
	if !strings.Contains(logs.String(), "usage field is not a number") || !strings.Contains(logs.String(), manifest.UsageImageInputTokens) {
		t.Fatalf("no warning for a string image count: %s", logs)
	}
}

// imageRules are the usage rules of a built-in openai image endpoint.
func imageRules(t *testing.T, id string) manifest.UsageRules {
	t.Helper()
	for _, p := range platforms.Builtin() {
		for _, e := range p.Endpoints {
			if p.ID == "openai" && e.ID == id {
				return *e.Usage
			}
		}
	}
	t.Fatalf("no openai endpoint %s", id)
	return manifest.UsageRules{}
}

// The rules of /v1/images/generations and /v1/images/edits read the official
// response: the JSON body's usage with or without the output breakdown, and
// the stream's completed event (the only one with usage, whose usage has no
// output breakdown in the reference: the whole output is the image output).
func TestImageEndpointRules(t *testing.T) {
	const withDetails = `{"created":1,"data":[{"b64_json":"aGk="}],"usage":{"input_tokens":50,"input_tokens_details":{"image_tokens":40,"text_tokens":10},` +
		`"output_tokens":4200,"output_tokens_details":{"image_tokens":4000,"text_tokens":200},"total_tokens":4250}}`
	const noDetails = `{"created":1,"data":[{"b64_json":"aGk="}],"usage":{"input_tokens":50,"input_tokens_details":{"image_tokens":40,"text_tokens":10},` +
		`"output_tokens":4200,"total_tokens":4250}}`
	for id, event := range map[string]string{"images_generations": "image_generation", "images_edits": "image_edit"} {
		rules := imageRules(t, id)
		if rules.Semantics != "inclusive" {
			t.Errorf("%s semantics %q", id, rules.Semantics)
		}
		for name, c := range map[string]struct {
			body string
			want core.UsageTokens
		}{
			"json with the output breakdown":    {withDetails, core.UsageTokens{Input: 50, Output: 4200, ImageInput: 40, ImageOutput: 4000}},
			"json without the output breakdown": {noDetails, core.UsageTokens{Input: 50, Output: 4200, ImageInput: 40}},
		} {
			u := New(rules)
			u.ApplyJSON([]byte(c.body))
			if got := u.Tokens(); got != c.want || len(u.Metrics) != 0 {
				t.Errorf("%s %s: tokens %+v metrics %v, want %+v", id, name, got, u.Metrics, c.want)
			}
		}

		completed := `{"type":"` + event + `.completed","b64_json":"aGk=","usage":{"input_tokens":50,"input_tokens_details":{"image_tokens":40,"text_tokens":10},"output_tokens":4000,"total_tokens":4050}}`
		completedWithDetails := `{"type":"` + event + `.completed","b64_json":"aGk=","usage":{"input_tokens":50,"input_tokens_details":{"image_tokens":40,"text_tokens":10},` +
			`"output_tokens":4200,"output_tokens_details":{"image_tokens":4000,"text_tokens":200},"total_tokens":4250}}`
		for name, c := range map[string]struct {
			data string
			want core.UsageTokens
		}{
			"stream as documented":            {completed, core.UsageTokens{Input: 50, Output: 4000, ImageInput: 40, ImageOutput: 4000}},
			"stream with an output breakdown": {completedWithDetails, core.UsageTokens{Input: 50, Output: 4200, ImageInput: 40, ImageOutput: 4200}},
		} {
			u := New(rules)
			u.ApplySSE(event+".partial_image", []byte(`{"type":"`+event+`.partial_image","b64_json":"aGk=","partial_image_index":0}`))
			if u.Final() || u.Tokens() != (core.UsageTokens{}) {
				t.Fatalf("%s: a partial image counted %+v", id, u.Tokens())
			}
			u.ApplySSE(event+".completed", []byte(c.data))
			if got := u.Tokens(); got != c.want || !u.Final() {
				t.Errorf("%s %s: tokens %+v final %v, want %+v", id, name, got, u.Final(), c.want)
			}
		}
		// The event is matched by its data type when the upstream wrote no
		// event: line.
		u := New(rules)
		u.ApplySSE("", []byte(completed))
		if u.Tokens().ImageOutput != 4000 {
			t.Errorf("%s: unnamed completed event not read: %+v", id, u.Tokens())
		}
	}
}

// The filter-sum form sums a field over the matching elements of an array;
// it is evaluated by Path itself, so only exact string equality counts and a
// missing array or no match is "not provided".
func TestPathFilterSum(t *testing.T) {
	const doc = `{"d":[{"m":"TEXT","n":7},{"m":"IMAGE","n":1290},{"m":"IMAGE","n":"10"},{"m":"image","n":5},{"m":"IMAGE"},{"n":3}],"x":2,"o":{"m":"IMAGE","n":9}}`
	const fs = `d.#(m=="IMAGE")#.n`
	for spec, want := range map[string]string{
		fs:                        "1300",
		` ` + fs + ` `:            "1300",
		`x+` + fs:                 "1302",
		`d.#(m=="TEXT")#.n`:       "7",
		`d.#(m=="AUDIO")#.n`:      "",
		`o.#(m=="IMAGE")#.n`:      "", // not an array
		`nope.#(m=="IMAGE")#.n`:   "",
		`nope+d.#(m=="AUDIO")#.n`: "",
	} {
		r := Path([]byte(doc), spec)
		got := ""
		if r.Exists() {
			got = r.Raw
			if r.Type != gjson.Number {
				t.Errorf("%s: type %s", spec, r.Type)
			}
		}
		if got != want {
			t.Errorf("Path(%s) = %q, want %q", spec, got, want)
		}
	}
}

// The built-in Gemini rules read an image model's answer: candidatesTokenCount
// (output) includes the IMAGE share of candidatesTokensDetails, read as
// image output tokens; an image in the prompt is image input. JSON and the
// stream's final chunk, on every generation endpoint. A text answer has no
// image share.
func TestGeminiImageModelUsage(t *testing.T) {
	var gem manifest.Platform
	for _, p := range platforms.Builtin() {
		if p.ID == manifest.PlatformGemini {
			gem = p
		}
	}
	const usage = `"usageMetadata":{"promptTokenCount":265,"candidatesTokenCount":1300,"totalTokenCount":1600,"thoughtsTokenCount":35,` +
		`"promptTokensDetails":[{"modality":"TEXT","tokenCount":7},{"modality":"IMAGE","tokenCount":258}],` +
		`"candidatesTokensDetails":[{"modality":"TEXT","tokenCount":10},{"modality":"IMAGE","tokenCount":1290}]},"modelVersion":"gemini-3-pro-image"`
	body := `{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"aGk="}}]},"finishReason":"STOP"}],` + usage + `}`
	want := core.UsageTokens{Input: 265, Output: 1335, ImageInput: 258, ImageOutput: 1290}
	for _, e := range gem.Endpoints {
		if e.Protocol != "gemini.generate" {
			continue
		}
		rules := For(manifest.AccountPlatform{Platform: gem.ID}, &e, &gem, e.Protocol)
		u := New(rules)
		if !e.Request.Stream {
			u.ApplyJSON([]byte(body))
		} else {
			u.ApplySSE("", []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"thinking","thought":true}]}}],"usageMetadata":{"promptTokenCount":265}}`))
			u.ApplySSE("", []byte(body))
		}
		if got := u.Tokens(); got != want || u.Model != "gemini-3-pro-image" {
			t.Errorf("%s: tokens %+v model %q, want %+v", e.ID, got, u.Model, want)
		}
	}
	u := New(For(manifest.AccountPlatform{Platform: gem.ID}, &gem.Endpoints[0], &gem, gem.Endpoints[0].Protocol))
	u.ApplyJSON([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,` +
		`"promptTokensDetails":[{"modality":"TEXT","tokenCount":5}],"candidatesTokensDetails":[{"modality":"TEXT","tokenCount":2}]}}`))
	if got := u.Tokens(); got != (core.UsageTokens{Input: 5, Output: 2}) {
		t.Errorf("text answer: %+v", got)
	}
}

// An account type's override of openai.images serves both its endpoints:
// each stream's completed event is read by the rule naming it.
func TestImagesOverrideServesBothEndpoints(t *testing.T) {
	rule := func(event string) manifest.SSEUsageMap {
		return manifest.SSEUsageMap{Event: event, Map: map[string]string{manifest.UsageOutputTokens: "usage.output_tokens"}}
	}
	ap := manifest.AccountPlatform{Usage: map[string]manifest.UsageRules{"openai.images": {
		SSE: []manifest.SSEUsageMap{rule("image_generation.completed"), rule("image_edit.completed")}}}}
	for id, event := range map[string]string{"images_generations": "image_generation.completed", "images_edits": "image_edit.completed"} {
		ep := manifest.Endpoint{ID: id, Protocol: "openai.images"}
		u := New(For(ap, &ep, nil, ep.Protocol))
		u.ApplySSE(event, []byte(`{"usage":{"output_tokens":7}}`))
		if u.Tokens().Output != 7 {
			t.Errorf("%s: %+v", id, u.Tokens())
		}
	}
}
