package engine

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func TestDescribeTransport(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{errors.New("connect failed: tcp connect error"), hubcore.CodeProxyError},
		{errors.New("proxy authentication required"), hubcore.CodeProxyError},
		{errors.New("socks handshake"), hubcore.CodeProxyError},
		{errors.New("reading https://cli-chat-proxy.grok.com/v1/responses: connection reset"), hubcore.CodeUpstreamBadGateway},
		{bridge.ErrLocalTransport, hubcore.CodeLocalBridgeUnavailable},
	} {
		if hub, _ := describeTransport(tc.err); hub.Code != tc.code {
			t.Errorf("%v = %s, want %s", tc.err, hub.Code, tc.code)
		}
	}
}

func TestSettingsAreNotChangedInPlace(t *testing.T) {
	c := Config{Endpoints: grok.OfficialEndpoints()}
	old, err := c.parseSettings(Settings{}, []byte(`{"session_pool_size":3}`))
	if err != nil {
		t.Fatal(err)
	}
	next, err := c.parseSettings(old, []byte(`{"session_pool_size":5}`))
	if err != nil || next.poolSize() != 5 || old.poolSize() != 3 {
		t.Errorf("next %d, old %d, %v", next.poolSize(), old.poolSize(), err)
	}
	if next, err = c.parseSettings(next, []byte(`{"session_pool_size":null}`)); err != nil || next.poolSize() != defaultPoolSize {
		t.Errorf("null = %d, %v", next.poolSize(), err)
	}
}

func TestNullRestoresEveryDefault(t *testing.T) {
	c := Config{Endpoints: grok.OfficialEndpoints()}
	set, err := c.parseSettings(Settings{}, []byte(`{"client_version":"9.9.9","client_identifier":"x","user_agent":"ua","default_base_url":"https://api.x.ai/v1",
		"session_pool_size":7,"session_ttl_minutes":10,"proactive_refresh_enabled":false,"request_compression_enabled":false,"web_sso_enabled":true,"require_proxy":true}`))
	if err != nil {
		t.Fatal(err)
	}
	one, err := c.parseSettings(set, []byte(`{"client_version":null}`))
	if err != nil || one.ClientVersion != "" || one.ClientIdentifier != "x" || one.UserAgent != "ua" || one.DefaultBaseURL != "https://api.x.ai/v1" {
		t.Errorf("one null = %+v, %v", one, err)
	}
	if set.requestCompression() || !(&Settings{}).requestCompression() {
		t.Error("request compression is on unless it was turned off")
	}
	if !set.webSSO() || !set.requireProxy() || (&Settings{}).webSSO() || (&Settings{}).requireProxy() {
		t.Error("web SSO and the required proxy are off unless they were turned on")
	}
	all, err := c.parseSettings(set, []byte(`{"client_version":null,"client_identifier":null,"user_agent":null,"default_base_url":null,
		"session_pool_size":null,"session_ttl_minutes":null,"proactive_refresh_enabled":null,"request_compression_enabled":null,"web_sso_enabled":null,"require_proxy":null}`))
	if err != nil || all != (Settings{}) {
		t.Errorf("all null = %+v, %v", all, err)
	}
}

// A console sends the default base URL back as it was shown it; that must not turn it into an override.
func TestTheDefaultBaseURLIsNotPinned(t *testing.T) {
	c := Config{Endpoints: grok.OfficialEndpoints()}
	for in, want := range map[string]string{c.Endpoints.CLIBase: "", c.Endpoints.CLIBase + "/": "", "https://api.x.ai/v1": "https://api.x.ai/v1"} {
		got, err := c.parseSettings(Settings{}, []byte(`{"default_base_url":"`+in+`"}`))
		if err != nil || got.DefaultBaseURL != want {
			t.Errorf("%s is saved as %q, want %q (%v)", in, got.DefaultBaseURL, want, err)
		}
	}
}

type result struct {
	out       string
	ids       []string
	failure   *callError
	completed bool
	calls     int
}

func stream(t *testing.T, kind grok.Kind, src io.Reader, canceled bool) result {
	t.Helper()
	var r result
	s := newEventStream(io.NopCloser(src), kind, streamHooks{
		responseID: func(id string) { r.ids = append(r.ids, id) },
		classify: func(object []byte) *callError {
			hub, effect := grok.StreamFailure(grok.Failure{Body: object, Model: "m"})
			return &callError{HubError: hub, effect: effect}
		},
		canceled: func() bool { return canceled },
		done:     func(f *callError, completed bool) { r.failure, r.completed, r.calls = f, completed, r.calls+1 },
	})
	raw, err := io.ReadAll(s)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	r.out = string(raw)
	if r.calls != 1 {
		t.Errorf("the end was reported %d times", r.calls)
	}
	return r
}

func TestEventStreamKeepsBytes(t *testing.T) {
	long := `data: {"type":"response.output_text.delta","delta":"` + strings.Repeat("x", 3*streamBuffer) + "\"}\r\n\r\n"
	media := "data: " + strings.Repeat("y", maxInspectedLine+streamBuffer) + "\n\n"
	src := ": ping\n\nevent: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\"}}\n\n" + long + media +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\"}}\n\n"
	r := stream(t, grok.KindResponses, strings.NewReader(src), false)
	if r.out != src || !r.completed || len(r.ids) != 1 || r.ids[0] != "r1" {
		t.Errorf("%d of %d bytes, completed %v, ids %v", len(r.out), len(src), r.completed, r.ids)
	}
}

func TestEventStreamFailures(t *testing.T) {
	own := "data: {\"type\":\"error\",\"code\":\"context_length_exceeded\",\"message\":\"too long\"}\n\n"
	if r := stream(t, grok.KindResponses, strings.NewReader(own), false); r.out != own || r.failure == nil || r.completed {
		t.Errorf("the request's own error changed: %s", r.out)
	}
	r := stream(t, grok.KindChat, strings.NewReader(`data: {"error":{"code":"model_quota_exhausted","message":"used up"}}`+"\n\n"), false)
	event := gjson.Parse(strings.TrimPrefix(r.out, "data: "))
	if event.Get("error.code").String() != hubcore.CodeModelQuotaExhausted || event.Get("error.model").String() != "m" || event.Get("error.message").String() == "" {
		t.Errorf("chat error = %s", r.out)
	}

	open := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\"}}\n\n"
	if r := stream(t, grok.KindResponses, strings.NewReader(open), false); !strings.HasPrefix(r.out, open) || !strings.Contains(r.out, "event: error\n") || r.failure == nil {
		t.Errorf("early end = %s", r.out)
	}
	const done = "data: [DONE]\n\n"
	for name, tc := range map[string]struct {
		kind      grok.Kind
		src       string
		completed bool
	}{
		"responses":           {grok.KindResponses, open + done, false},
		"images":              {grok.KindImages, "data: {\"type\":\"image_generation.partial_image\"}\n\n" + done, true},
		"images without end":  {grok.KindImages, "data: {\"b64_json\":\"AA\"}\n\n", true},
		"huge images":         {grok.KindImages, "data: {\"b64_json\":\"" + strings.Repeat("A", maxInspectedLine+streamBuffer) + "\"}\n\n", true},
		"no images":           {grok.KindImages, ": ping\n\n", false},
		"chat":                {grok.KindChat, "data: {}\n\n" + done, true},
		"completed responses": {grok.KindResponses, open + "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\"}}\n\n" + done, true},
		"completed images":    {grok.KindImages, "data: {\"type\":\"image_edit.completed\"}\n\n" + done, true},
		"a huge last event":   {grok.KindImages, "data: {\"type\":\"image_generation.completed\",\"b64_json\":\"" + strings.Repeat("A", maxInspectedLine+streamBuffer) + "\"}\n\n", true},
	} {
		r := stream(t, tc.kind, strings.NewReader(tc.src), false)
		if r.completed != tc.completed || (r.failure == nil) != tc.completed || strings.Contains(r.out, hubcore.CodeUpstreamBadGateway) == tc.completed || !strings.HasPrefix(r.out, tc.src) {
			t.Errorf("%s: completed %v, failure %v", name, r.completed, r.failure)
		}
	}
	if r := stream(t, grok.KindChat, strings.NewReader("data: {}\n\n"), false); !strings.Contains(r.out, hubcore.CodeUpstreamBadGateway) {
		t.Errorf("early chat end = %s", r.out)
	}
	if r := stream(t, grok.KindResponses, strings.NewReader(open), true); r.out != open || r.failure != nil || r.completed {
		t.Errorf("a caller hanging up counts as a failure: %+v", r)
	}
}
