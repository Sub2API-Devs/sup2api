package gateway

import (
	"slices"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/tidwall/gjson"
)

// A conversion is given the session value the sticky rule took, as it was
// taken (it becomes the cache key, canon SetSessionCacheKey); nothing when
// no rule takes one or sticky sessions are off.
func TestConversionSessionKey(t *testing.T) {
	const session = "user_0123_account__session_4567"
	for _, c := range []struct {
		name   string
		sticky bool
		body   map[string]any
		want   string
	}{
		{"metadata.user_id", true, withSession(body(testModel, false), session), session},
		{"no session value", true, body(testModel, false), ""},
		{"sticky sessions off", false, withSession(body(testModel, false), session), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeConv{}
			e, _, _ := convEnv(t, f)
			disableNative(e)
			if c.sticky {
				e.enableSticky(onFailureFailover)
			}
			if r := e.messages(c.body); r.status != 200 {
				t.Fatalf("status %d %s", r.status, r.body)
			}
			if len(f.sessions) == 0 || slices.ContainsFunc(f.sessions, func(s string) bool { return s != c.want }) {
				t.Fatalf("session keys %q, want %q", f.sessions, c.want)
			}
		})
	}
}

// The built-in conversions write the session value as the upstream's
// prompt_cache_key, and keep the client's own.
func TestBuiltinConversionCacheKey(t *testing.T) {
	const claude = `{"model": "m", "max_tokens": 8, "metadata": {"user_id": "u1"}, "messages": [{"role": "user", "content": "hi"}]}`
	const chat = `{"model": "m", "messages": [{"role": "user", "content": "hi"}]}`
	const chatKey = `{"model": "m", "prompt_cache_key": "client", "messages": [{"role": "user", "content": "hi"}]}`
	for _, c := range []struct{ from, to, body, session, want string }{
		{"anthropic.messages", "openai.responses", claude, "u1", "u1"},
		{"anthropic.messages", "openai.chat", claude, "u1", "u1"},
		{"anthropic.messages", "openai.responses", claude, "", ""},
		{"openai.chat", "openai.responses", chat, "s1", "s1"},
		{"openai.chat", "openai.responses", chatKey, "client", "client"},
		{"openai.chat", "openai.responses", chatKey, "other", "client"},
	} {
		conv, ok := convert.Default().Resolve(c.from, c.to)
		if !ok {
			t.Fatalf("no pair %s -> %s", c.from, c.to)
		}
		_, out, err := conv.Prepare([]byte(c.body), convert.Options{Model: "m", SessionKey: c.session})
		if err != nil {
			t.Fatal(err)
		}
		if got := gjson.GetBytes(out, "prompt_cache_key"); got.String() != c.want || got.Exists() != (c.want != "") {
			t.Errorf("%s -> %s with %q: prompt_cache_key %s, want %q", c.from, c.to, c.session, got.Raw, c.want)
		}
	}
}
