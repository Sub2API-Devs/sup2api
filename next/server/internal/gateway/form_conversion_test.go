package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// D29 (CONTRACTS §155, §156): the two stream modes of gemini.generate,
// generateContent and its formOf partner streamGenerateContent, serve each
// other by the form conversion, so an account type declaring only one of
// the two endpoints serves the clients of both.

// A Gemini image chunk: its usage counts image output tokens by modality,
// which the IR has no place for and the bill reads (CONTRACTS §154.6).
const gemImageUsage = `"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1290,"totalTokenCount":1300,` +
	`"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1290}]}`

// formUpstream is a Gemini upstream answering each endpoint in its own
// form; it records the paths it was called on.
type formUpstream struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	// image: answer an image reply instead of the text one.
	image bool
}

func newFormUpstream(t *testing.T) *formUpstream {
	u := &formUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		u.mu.Lock()
		u.paths = append(u.paths, r.URL.Path)
		image := u.image
		u.mu.Unlock()
		img := `{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgo="}}]},"finishReason":"STOP","index":0}],` + gemImageUsage + `,"responseId":"r2"}`
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			if image {
				sseData(w, "", img)
				return
			}
			sseData(w, "", gemText)
			sseData(w, "", gemStop)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if image {
			_, _ = io.WriteString(w, img)
			return
		}
		// Google answers generateContent pretty printed.
		_, _ = io.WriteString(w, strings.Replace(gemWhole, `"candidates":`, "\n  \"candidates\": ", 1))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *formUpstream) last() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.paths) == 0 {
		return ""
	}
	return u.paths[len(u.paths)-1]
}

// formEnv is a Gemini account (31) of a type declaring the Gemini
// endpoints endpoints, on the upstream u; streamOnly lists the type's
// AccountPlatform.streamOnly. The plugin picks the path by the endpoint the
// core sends the request upstream on (RequestMeta.upstream_endpoint).
func formEnv(t *testing.T, u *formUpstream, streamOnly []string, endpoints ...string) *env {
	gp := &fakePlatform{route: func(in *pluginv1.ExecuteRequest) string {
		m := in.GetMeta()
		ep, _ := platforms.Endpoint("gemini", m.GetUpstreamEndpoint())
		return u.srv.URL + strings.Replace(ep.Path, ":model", m.GetModel(), 1) + map[bool]string{true: "?alt=sse"}[ep.Request.Stream]
	}}
	return newEnv(t, func(e *env) {
		e.conv = convert.Default()
		e.addAccountType("gemone", "apikey", gp, manifest.AccountPlatform{Platform: "gemini", Answer: manifest.AnswerPassthrough,
			Endpoints: endpoints, StreamOnly: streamOnly})
		e.accounts.addTyped(testGroup, 31, 99, "gem-31", "gemone", "apikey")
		e.accounts.groups[testGroup] = []int64{31}
		e.pricer.rules["gemini-2.5-pro"] = &core.PriceRule{ID: 10, Model: "gemini-2.5-pro", Mode: "visual"}
	})
}

var formGen = map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}

const (
	formPathWhole = "/v1beta/models/gemini-2.5-pro:generateContent"
	formPathSSE   = "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse"
	formPathArray = "/v1beta/models/gemini-2.5-pro:streamGenerateContent"
)

func formKey() map[string]string { return map[string]string{"x-goog-api-key": testKey} }

// checkFormRecord checks the record of a request served by the form
// conversion: successful, billed on the upstream's usage, of
// gemini.generate both sides, the conversion marked form and the core's.
func checkFormRecord(t *testing.T, rec *core.UsageRecord, stream bool, tokens core.UsageTokens) {
	t.Helper()
	c := rec.Conversion
	if !rec.Success || !rec.Billable || rec.Stream != stream || rec.Protocol != "gemini.generate" || rec.UpstreamProtocol != "gemini.generate" ||
		rec.Tokens != tokens || rec.Answer != nil || rec.ResponseMismatch != "" || c == nil || c.Kind != core.ConversionKindForm || c.Grade != "good" ||
		strings.Join(c.Hops, ",") != "gemini.generate,gemini.generate" ||
		c.Inbound == nil || c.Inbound.Provider != "core" || c.Inbound.ThirdParty || c.Outbound.ThirdParty ||
		len(c.Lost) != 0 || len(c.ResponseLost) != 0 {
		t.Fatalf("record %+v conversion %+v", rec, c)
	}
}

var formTextTokens = core.UsageTokens{Input: 10, Output: 2}

// A type declaring only streamGenerateContent serves generateContent
// clients: the request goes to the stream endpoint and its event stream is
// collected into the JSON reply, billed on the stream's usage.
func TestFormConversionWholeClientStreamUpstream(t *testing.T) {
	u := newFormUpstream(t)
	e := formEnv(t, u, nil, "stream_generate_content")
	r := e.post(formPathWhole, formGen, formKey())
	if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "application/json") ||
		r.json().Get("candidates.0.content.parts.0.text").String() != "hello world" ||
		r.json().Get("usageMetadata.candidatesTokenCount").Int() != 2 {
		t.Fatalf("%d %s %s", r.status, r.header.Get("Content-Type"), r.body)
	}
	if p := u.last(); !strings.HasSuffix(p, ":streamGenerateContent") {
		t.Fatalf("upstream path %s", p)
	}
	checkFormRecord(t, e.record(), false, formTextTokens)

	// The image tokens counted by modality survive the collection.
	u.image = true
	r = e.post(formPathWhole, formGen, formKey())
	if r.status != http.StatusOK || r.json().Get("candidates.0.content.parts.0.inlineData.mimeType").String() != "image/png" ||
		r.json().Get("usageMetadata.candidatesTokensDetails.0.modality").String() != "IMAGE" {
		t.Fatalf("image %d %s", r.status, r.body)
	}
	checkFormRecord(t, e.record(), false, core.UsageTokens{Input: 10, Output: 1290, ImageOutput: 1290})
}

// A type declaring only generateContent serves streamGenerateContent
// clients, SSE and Google's JSON array alike: the whole reply is the one
// event of the stream, as it is.
func TestFormConversionStreamClientWholeUpstream(t *testing.T) {
	u := newFormUpstream(t)
	e := formEnv(t, u, nil, "generate_content")

	r := e.post(formPathSSE, formGen, formKey())
	out := string(r.body)
	if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "text/event-stream") ||
		strings.Count(out, "data: ") != 1 || !strings.Contains(out, `"text":"hello world"`) || !strings.Contains(out, `"candidatesTokenCount":2`) {
		t.Fatalf("sse %d %s", r.status, out)
	}
	if p := u.last(); !strings.HasSuffix(p, ":generateContent") {
		t.Fatalf("upstream path %s", p)
	}
	checkFormRecord(t, e.record(), true, formTextTokens)

	r = e.post(formPathArray, formGen, formKey())
	arr := r.json()
	if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "application/json") || !arr.IsArray() ||
		len(arr.Array()) != 1 || arr.Get("0.candidates.0.content.parts.0.text").String() != "hello world" {
		t.Fatalf("array %d %s", r.status, r.body)
	}
	checkFormRecord(t, e.record(), true, formTextTokens)

	u.image = true
	r = e.post(formPathSSE, formGen, formKey())
	if r.status != http.StatusOK || !strings.Contains(string(r.body), `"modality":"IMAGE"`) {
		t.Fatalf("image %d %s", r.status, r.body)
	}
	checkFormRecord(t, e.record(), true, core.UsageTokens{Input: 10, Output: 1290, ImageOutput: 1290})
}

// Only form partners stand in for each other: a type declaring the v1
// endpoints does not serve a v1beta client of the same protocol. The
// endpoint a type declares is native and stays so.
func TestFormConversionOnlyPartners(t *testing.T) {
	u := newFormUpstream(t)
	e := formEnv(t, u, nil, "generate_content_v1", "stream_generate_content_v1")
	for _, path := range []string{formPathWhole, formPathSSE} {
		if r := e.post(path, formGen, formKey()); r.status != http.StatusNotFound {
			t.Fatalf("%s on the v1 endpoints: %d %s", path, r.status, r.body)
		}
	}
	e = formEnv(t, u, nil, "generate_content")
	r := e.post(formPathWhole, formGen, formKey())
	if rec := e.record(); r.status != http.StatusOK || rec.Conversion != nil || rec.UpstreamProtocol != "gemini.generate" {
		t.Fatalf("native %d %s %+v", r.status, r.body, rec.Conversion)
	}
}

// An account's protocol binding judges the form conversion as any request
// of the protocol: closing gemini.generate closes it; no extra protocol is
// needed to open it.
func TestFormConversionFollowsProtocol(t *testing.T) {
	u := newFormUpstream(t)
	e := formEnv(t, u, nil, "stream_generate_content")
	e.accounts.bind(31, []string{})
	if r := e.post(formPathWhole, formGen, formKey()); r.status == http.StatusOK {
		t.Fatalf("closed protocol served: %d %s", r.status, r.body)
	}
	e.accounts.bind(31, []string{"gemini.generate"})
	if r := e.post(formPathWhole, formGen, formKey()); r.status != http.StatusOK {
		t.Fatalf("open protocol: %d %s", r.status, r.body)
	}
	e.record()
}

// streamOnly on the stream endpoint (D29 left it unverified): a type
// declaring only streamGenerateContent as stream-only serves generateContent
// clients the same way, and its native stream clients as before.
func TestFormConversionStreamOnly(t *testing.T) {
	u := newFormUpstream(t)
	e := formEnv(t, u, []string{"gemini.generate"}, "stream_generate_content")
	r := e.post(formPathWhole, formGen, formKey())
	if r.status != http.StatusOK || r.json().Get("candidates.0.content.parts.0.text").String() != "hello world" {
		t.Fatalf("whole %d %s", r.status, r.body)
	}
	checkFormRecord(t, e.record(), false, formTextTokens)
	r = e.post(formPathSSE, formGen, formKey())
	if rec := e.record(); r.status != http.StatusOK || strings.Count(string(r.body), "data: ") != 2 || rec.Conversion != nil {
		t.Fatalf("native stream %d %s", r.status, r.body)
	}
}

// A request converted to gemini.generate goes to the endpoint of its stream
// mode the type declares, else to the other form, whose answer the gateway
// reshapes before converting it (CONTRACTS §156): an OpenAI chat client
// served by a type declaring one Gemini endpoint, whole and streaming.
func TestConvertedFormConversion(t *testing.T) {
	u := newFormUpstream(t)
	chat := map[string]any{"model": "gemini-2.5-pro", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	for _, c := range []struct {
		endpoint, path string
		stream         bool
	}{
		{"stream_generate_content", ":streamGenerateContent", false},
		{"generate_content", ":generateContent", true},
	} {
		e := formEnv(t, u, nil, c.endpoint)
		e.accounts.open(31, "openai.chat")
		chat["stream"] = c.stream
		r := e.post("/v1/chat/completions", chat, bearer())
		if r.status != http.StatusOK || !strings.Contains(string(r.body), "hello world") {
			t.Fatalf("%s: %d %s", c.endpoint, r.status, r.body)
		}
		if p := u.last(); !strings.HasSuffix(p, c.path) {
			t.Fatalf("%s: upstream path %s", c.endpoint, p)
		}
		rec := e.record()
		if !rec.Success || rec.Stream != c.stream || rec.Protocol != "openai.chat" || rec.UpstreamProtocol != "gemini.generate" ||
			rec.Conversion == nil || rec.Conversion.Kind != "" || rec.Tokens != formTextTokens {
			t.Fatalf("%s: record %+v conversion %+v", c.endpoint, rec, rec.Conversion)
		}
	}
}
