package httpapi_test

import (
	"strings"
	"testing"
	"time"
)

func TestUpstreamCookiesAreEncryptedInValkey(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	e.xai.on("/v1/models", answer(200, `{}`, "Set-Cookie", "sso=PLAINCOOKIE; Path=/; Max-Age=600"))
	e.want(e.do("GET", "/v1/models", acc.key, ""), 200)
	e.want(e.do("POST", "/v1/responses", acc.key, responsesBody), 200)
	if got := e.xai.last(t, "/v1/responses").Header.Get("Cookie"); got != "sso=PLAINCOOKIE" {
		t.Errorf("cookie sent = %q", got)
	}
	sessions := 0
	db := e.mr.DB(1)
	for _, key := range db.Keys() {
		value, err := db.Get(key)
		if err != nil {
			continue // not a string
		}
		if strings.Contains(value, "PLAINCOOKIE") {
			t.Errorf("%s holds the cookie in plain text", key)
		}
		if strings.Contains(key, ":kv:session:") {
			sessions++
			if !strings.HasPrefix(value, "enc:v1:") {
				t.Errorf("%s is not encrypted: %s", key, value)
			}
		}
	}
	if sessions < 3 {
		t.Errorf("%d session entries, want the slots, the response and the cookies", sessions)
	}
	if strings.Contains(e.mr.Dump(), "PLAINCOOKIE") {
		t.Error("the cookie is in Valkey")
	}
}

// Once the Hub forgets a response, another caller could continue it.
func TestResponseOwnersOutliveTheConversation(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	owner, other := e.caller(acc, 1, 1, false), e.caller(acc, 2, 2, false)
	e.want(e.do("POST", "/v1/responses", acc.key, responsesBody, owner...), 200)
	owned := func() time.Duration {
		for _, key := range e.mr.DB(1).Keys() {
			if strings.Contains(key, ":resp:") && strings.HasSuffix(key, "resp_1") {
				return e.mr.DB(1).TTL(key)
			}
		}
		t.Fatal("nobody owns resp_1")
		return 0
	}
	if left := owned(); left < 7*24*time.Hour-time.Minute {
		t.Errorf("the owner is known for %v", left)
	}
	e.mr.FastForward(3 * 24 * time.Hour)
	followUp := `{"model":"m","input":"hi","stream":true,"previous_response_id":"resp_1"}`
	e.wantError(e.do("POST", "/v1/responses", acc.key, followUp, other...), 400, "invalid_request")
	if left := owned(); left > 5*24*time.Hour {
		t.Errorf("a refused caller prolonged the entry to %v", left)
	}
	e.xai.on("/v1/responses", sse(`{"type":"response.completed","response":{"id":"resp_2"}}`))
	e.want(e.do("POST", "/v1/responses", acc.key, followUp, owner...), 200)
	if left := owned(); left < 7*24*time.Hour-time.Minute {
		t.Errorf("after a follow-up the owner is known for %v", left)
	}
}

func TestResponsesNeedTheirLastEvent(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	e.xai.on("/v1/responses", sse(`{"type":"response.created","response":{"id":"r"}}`, `[DONE]`))
	r := e.want(e.do("POST", "/v1/responses", acc.key, responsesBody), 200)
	if !strings.Contains(string(r.Body), "event: error\n") || !strings.Contains(string(r.Body), "upstream_bad_gateway") {
		t.Errorf("answer = %s", r.Body)
	}
	if _, lastError := e.status(acc.id); !strings.Contains(lastError, "upstream_bad_gateway") {
		t.Errorf("last error = %q", lastError)
	}
}

func TestNullSettingRestoresTheDefault(t *testing.T) {
	e := newEnv(t)
	e.want(e.do("PUT", "/api/v1/settings", e.admin, `{"client_version":"9.9.9","session_pool_size":7}`), 200)
	r := e.want(e.do("PUT", "/api/v1/settings", e.admin, `{"client_version":null,"session_pool_size":null}`), 200)
	if r.get("data.configured_client_version").String() != "" || r.get("data.client_version").String() != "1.0.45" || r.get("data.session_pool_size").Int() != 4 {
		t.Errorf("settings = %s", r.Body)
	}
}

func TestUnknownGrokPathsAreNotTheConsole(t *testing.T) {
	e := newEnv(t)
	for _, call := range [][2]string{{"GET", "/grok"}, {"GET", "/grok/"}, {"GET", "/grok/v1/nope"}, {"GET", "/grok/v1/tts"}, {"GET", "/grok/app.js"}, {"POST", "/grok/v1/nope"}} {
		r := e.wantError(e.do(call[0], call[1], "", ""), 404, "not_found")
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") || r.Header.Get("Cache-Control") != "no-store" || r.get("error.message").String() != "route not found" {
			t.Errorf("%v = %v %s", call, r.Header, r.Body)
		}
	}
	for _, path := range []string{"/", "/accounts", "/grokking"} {
		if r := e.want(e.do("GET", path, "", ""), 200); !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") {
			t.Errorf("%s = %v", path, r.Header)
		}
	}
	e.wantError(e.do("GET", "/grok/v1/videos/1", "", ""), 401, "unauthorized") // a real route
}
