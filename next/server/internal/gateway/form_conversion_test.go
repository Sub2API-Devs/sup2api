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
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// D29 (CONTRACTS §155): gemini.generate and gemini.stream_generate serve
// each other by the form conversion, so an account type declaring only one
// of the two endpoints serves the clients of both.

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

// formEnv is a Gemini account (31) of a type declaring the one Gemini
// endpoint endpoint, on the upstream u; streamOnly lists the type's
// AccountPlatform.streamOnly. conv false runs the gateway without the form
// conversion (the registry of before D29).
func formEnv(t *testing.T, u *formUpstream, endpoint string, streamOnly []string, conv bool) *env {
	gp := &fakePlatform{route: func(in *pluginv1.ExecuteRequest) string {
		m := in.GetMeta()
		if m.GetProtocol() == "gemini.stream_generate" {
			return u.srv.URL + "/v1beta/models/" + m.GetModel() + ":streamGenerateContent?alt=sse"
		}
		return u.srv.URL + "/v1beta/models/" + m.GetModel() + ":generateContent"
	}}
	return newEnv(t, func(e *env) {
		e.conv = convert.Default()
		if !conv {
			e.conv = noFormRegistry(t)
		}
		e.addAccountType("gemone", "apikey", gp, manifest.AccountPlatform{Platform: "gemini", Answer: manifest.AnswerPassthrough,
			Endpoints: []string{endpoint}, StreamOnly: streamOnly})
		e.accounts.addTyped(testGroup, 31, 99, "gem-31", "gemone", "apikey")
		e.accounts.groups[testGroup] = []int64{31}
		e.pricer.rules["gemini-2.5-pro"] = &core.PriceRule{ID: 10, Model: "gemini-2.5-pro", Mode: "visual"}
	})
}

// noFormRegistry is the default registry without the form conversions,
// as the gateway of before D29 routed these requests: the two Gemini
// protocols keep their one API (no conversion through the IR between
// them), and with the inbound side of gemini.stream_generate and the
// outbound side of gemini.generate left out no form pair is made either
// (addFormPairs needs both sides of the upstream protocol). The other
// pairs do not matter here.
func noFormRegistry(t *testing.T) *convert.Registry {
	t.Helper()
	var units []convert.Unit
	for _, u := range convert.Builtin() {
		switch u.Protocol {
		case "gemini.stream_generate":
			u.Inbound = nil
		case "gemini.generate":
			u.Outbound = nil
		}
		units = append(units, u)
	}
	r := convert.NewRegistry(units...)
	if r.CanConvert("gemini.generate", "gemini.stream_generate") || r.CanConvert("gemini.stream_generate", "gemini.generate") {
		t.Fatal("the registry of before D29 converts between the Gemini protocols")
	}
	return r
}

var formGen = map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}

const (
	formPathWhole = "/v1beta/models/gemini-2.5-pro:generateContent"
	formPathSSE   = "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse"
	formPathArray = "/v1beta/models/gemini-2.5-pro:streamGenerateContent"
)

func formKey() map[string]string { return map[string]string{"x-goog-api-key": testKey} }

// checkFormRecord checks the record of a request served by the form
// conversion from client protocol to upstream protocol: successful, billed
// on the upstream's usage, the conversion marked form and the core's.
func checkFormRecord(t *testing.T, rec *core.UsageRecord, client, upstream string, stream bool, tokens core.UsageTokens) {
	t.Helper()
	c := rec.Conversion
	if !rec.Success || !rec.Billable || rec.Stream != stream || rec.Protocol != client || rec.UpstreamProtocol != upstream ||
		rec.Tokens != tokens || rec.Answer != nil || rec.ResponseMismatch != "" || c == nil || c.Kind != core.ConversionKindForm || c.Grade != "good" ||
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
	e := formEnv(t, u, "stream_generate_content", nil, true)
	r := e.post(formPathWhole, formGen, formKey())
	if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "application/json") ||
		r.json().Get("candidates.0.content.parts.0.text").String() != "hello world" ||
		r.json().Get("usageMetadata.candidatesTokenCount").Int() != 2 {
		t.Fatalf("%d %s %s", r.status, r.header.Get("Content-Type"), r.body)
	}
	if p := u.last(); !strings.HasSuffix(p, ":streamGenerateContent") {
		t.Fatalf("upstream path %s", p)
	}
	checkFormRecord(t, e.record(), "gemini.generate", "gemini.stream_generate", false, formTextTokens)

	// The image tokens counted by modality survive the collection.
	u.image = true
	r = e.post(formPathWhole, formGen, formKey())
	if r.status != http.StatusOK || r.json().Get("candidates.0.content.parts.0.inlineData.mimeType").String() != "image/png" ||
		r.json().Get("usageMetadata.candidatesTokensDetails.0.modality").String() != "IMAGE" {
		t.Fatalf("image %d %s", r.status, r.body)
	}
	checkFormRecord(t, e.record(), "gemini.generate", "gemini.stream_generate", false,
		core.UsageTokens{Input: 10, Output: 1290, ImageOutput: 1290})
}

// A type declaring only generateContent serves streamGenerateContent
// clients, SSE and Google's JSON array alike: the whole reply is the one
// event of the stream, as it is.
func TestFormConversionStreamClientWholeUpstream(t *testing.T) {
	u := newFormUpstream(t)
	e := formEnv(t, u, "generate_content", nil, true)

	r := e.post(formPathSSE, formGen, formKey())
	out := string(r.body)
	if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "text/event-stream") ||
		strings.Count(out, "data: ") != 1 || !strings.Contains(out, `"text":"hello world"`) || !strings.Contains(out, `"candidatesTokenCount":2`) {
		t.Fatalf("sse %d %s", r.status, out)
	}
	if p := u.last(); !strings.HasSuffix(p, ":generateContent") {
		t.Fatalf("upstream path %s", p)
	}
	checkFormRecord(t, e.record(), "gemini.stream_generate", "gemini.generate", true, formTextTokens)

	r = e.post(formPathArray, formGen, formKey())
	arr := r.json()
	if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "application/json") || !arr.IsArray() ||
		len(arr.Array()) != 1 || arr.Get("0.candidates.0.content.parts.0.text").String() != "hello world" {
		t.Fatalf("array %d %s", r.status, r.body)
	}
	checkFormRecord(t, e.record(), "gemini.stream_generate", "gemini.generate", true, formTextTokens)

	u.image = true
	r = e.post(formPathSSE, formGen, formKey())
	if r.status != http.StatusOK || !strings.Contains(string(r.body), `"modality":"IMAGE"`) {
		t.Fatalf("image %d %s", r.status, r.body)
	}
	checkFormRecord(t, e.record(), "gemini.stream_generate", "gemini.generate", true,
		core.UsageTokens{Input: 10, Output: 1290, ImageOutput: 1290})
}

// Before D29 the clients of the endpoint the type does not declare got a
// 404; the endpoint it declares is native and stays so.
func TestFormConversionBeforeD29(t *testing.T) {
	u := newFormUpstream(t)
	for _, c := range []struct{ endpoint, path string }{
		{"stream_generate_content", formPathWhole},
		{"generate_content", formPathSSE},
		{"generate_content", formPathArray},
	} {
		e := formEnv(t, u, c.endpoint, nil, false)
		if r := e.post(c.path, formGen, formKey()); r.status != http.StatusNotFound {
			t.Fatalf("%s on %s without the form conversion: %d %s", c.path, c.endpoint, r.status, r.body)
		}
	}
	e := formEnv(t, u, "generate_content", nil, true)
	r := e.post(formPathWhole, formGen, formKey())
	if rec := e.record(); r.status != http.StatusOK || rec.Conversion != nil || rec.UpstreamProtocol != "gemini.generate" {
		t.Fatalf("native %d %s %+v", r.status, r.body, rec.Conversion)
	}
}

// An account restricting its protocols is judged on the sibling, the
// protocol its type declares: closing it closes the form conversion too;
// no extra protocol is needed to open it.
func TestFormConversionFollowsSibling(t *testing.T) {
	u := newFormUpstream(t)
	e := formEnv(t, u, "stream_generate_content", nil, true)
	e.accounts.bind(31, []string{})
	if r := e.post(formPathWhole, formGen, formKey()); r.status == http.StatusOK {
		t.Fatalf("closed sibling served: %d %s", r.status, r.body)
	}
	e.accounts.bind(31, []string{"gemini.stream_generate"})
	if r := e.post(formPathWhole, formGen, formKey()); r.status != http.StatusOK {
		t.Fatalf("open sibling: %d %s", r.status, r.body)
	}
	e.record()
}

// streamOnly on the stream endpoint (D29 left it unverified): a type
// declaring only streamGenerateContent as stream-only serves generateContent
// clients the same way, and its native stream clients as before.
func TestFormConversionStreamOnly(t *testing.T) {
	u := newFormUpstream(t)
	e := formEnv(t, u, "stream_generate_content", []string{"gemini.stream_generate"}, true)
	r := e.post(formPathWhole, formGen, formKey())
	if r.status != http.StatusOK || r.json().Get("candidates.0.content.parts.0.text").String() != "hello world" {
		t.Fatalf("whole %d %s", r.status, r.body)
	}
	checkFormRecord(t, e.record(), "gemini.generate", "gemini.stream_generate", false, formTextTokens)
	r = e.post(formPathSSE, formGen, formKey())
	if rec := e.record(); r.status != http.StatusOK || strings.Count(string(r.body), "data: ") != 2 || rec.Conversion != nil {
		t.Fatalf("native stream %d %s", r.status, r.body)
	}
	// Without the form conversion streamOnly alone does not reach it.
	e = formEnv(t, u, "stream_generate_content", []string{"gemini.stream_generate"}, false)
	if r := e.post(formPathWhole, formGen, formKey()); r.status != http.StatusNotFound {
		t.Fatalf("streamOnly without the form conversion: %d %s", r.status, r.body)
	}
}
