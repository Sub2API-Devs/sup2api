package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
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
// prompt_cache_key, keep the client's own, and fall back to Anthropic
// metadata.user_id when no session cache key was populated.
func TestBuiltinConversionCacheKey(t *testing.T) {
	const claude = `{"model": "m", "max_tokens": 8, "metadata": {"user_id": "u1"}, "messages": [{"role": "user", "content": "hi"}]}`
	const claudeNoUser = `{"model": "m", "max_tokens": 8, "messages": [{"role": "user", "content": "hi"}]}`
	const chat = `{"model": "m", "messages": [{"role": "user", "content": "hi"}]}`
	const chatKey = `{"model": "m", "prompt_cache_key": "client", "messages": [{"role": "user", "content": "hi"}]}`
	for _, c := range []struct{ from, to, body, session, want string }{
		{"anthropic.messages", "openai.responses", claude, "u1", "u1"},
		{"anthropic.messages", "openai.chat", claude, "u1", "u1"},
		{"anthropic.messages", "openai.responses", claude, "sticky-win", "sticky-win"},
		{"anthropic.messages", "openai.chat", claude, "sticky-win", "sticky-win"},
		{"anthropic.messages", "openai.responses", claude, "", "u1"},
		{"anthropic.messages", "openai.chat", claude, "", "u1"},
		{"anthropic.messages", "openai.responses", claudeNoUser, "", ""},
		{"anthropic.messages", "openai.chat", claudeNoUser, "", ""},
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

// TestAnthropicMessagesToOpenAIPromptCacheKeyEndToEnd verifies through the
// full gateway HTTP pipeline (/v1/messages -> sticky resolution -> IR
// conversion -> OpenAI Responses and Chat upstreams) that prompt_cache_key is
// populated from body:metadata.user_id (both <= 64 raw and > 64 SHA-256 hex,
// whether sticky sessions are enabled or disabled) and from
// header:x-claude-code-session-id via the built-in claude-code-session rule.
func TestAnthropicMessagesToOpenAIPromptCacheKeyEndToEnd(t *testing.T) {
	var (
		mu      sync.Mutex
		gotPath string
		gotBody []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPath = r.URL.Path
		gotBody = raw
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","created_at":1700000000,"model":"` + testModel + `","status":"completed",` +
				`"output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],` +
				`"usage":{"input_tokens":11,"output_tokens":3,"total_tokens":14}}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"chatcmpl_1","object":"chat.completion","created":1700000000,"model":"` + testModel + `",` +
				`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
				`"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	shortUser := "user_cc_short_01"
	longUser := "user_" + strings.Repeat("d", 64) + "_account_11111111-2222-3333-4444-555555555555_session_aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	longUserSum := sha256.Sum256([]byte(longUser))
	longUserHex := hex.EncodeToString(longUserSum[:])

	shortHdr := "cc-sess-hdr-42"
	longHdr := "cc-sess-hdr-" + strings.Repeat("x", 64)
	longHdrSum := sha256.Sum256([]byte(longHdr))
	longHdrHex := hex.EncodeToString(longHdrSum[:])

	for _, target := range []struct {
		name     string
		endpoint string
		wantPath string
	}{
		{"responses", "responses", "/v1/responses"},
		{"chat", "chat_completions", "/v1/chat/completions"},
	} {
		for _, stickyOn := range []bool{true, false} {
			mode := "sticky_off"
			if stickyOn {
				mode = "sticky_on"
			}
			t.Run(target.name+"_"+mode, func(t *testing.T) {
				e := newEnv(t, func(e *env) { e.conv = convert.Default() })
				disableNative(e)
				if stickyOn {
					e.enableSticky(onFailureFailover)
				}
				plat := &fakePlatform{route: func(*pluginv1.ExecuteRequest) string { return srv.URL + target.wantPath }}
				e.addAccountType("oai", "acct", plat, manifest.AccountPlatform{
					Platform:  manifest.PlatformOpenAI,
					Answer:    manifest.AnswerPassthrough,
					Endpoints: []string{target.endpoint},
				})
				e.accounts.addTyped(testGroup, 10, 100, "oai-10", "oai", "acct")
				e.accounts.groups[testGroup] = []int64{10}
				e.accounts.serveOn(10, "anthropic.messages")

				check := func(name string, reqBody map[string]any, headers map[string]string, want string) {
					t.Helper()
					r := e.do("/v1/messages", reqBody, headers)
					if r.status != http.StatusOK {
						t.Fatalf("%s: status %d %s", name, r.status, r.body)
					}
					mu.Lock()
					path, up := gotPath, append([]byte(nil), gotBody...)
					mu.Unlock()
					if path != target.wantPath {
						t.Fatalf("%s: upstream path = %q, want %q", name, path, target.wantPath)
					}
					got := gjson.GetBytes(up, "prompt_cache_key")
					if got.String() != want || got.Exists() != (want != "") {
						t.Fatalf("%s: upstream prompt_cache_key = %s, want %q; body=%s", name, got.Raw, want, up)
					}
					_ = e.record()
				}

				// body:metadata.user_id <= 64 and > 64 work both when sticky is on and when sticky is off.
				check("short_user_id", withSession(body(testModel, false), shortUser), nil, shortUser)
				check("long_user_id", withSession(body(testModel, false), longUser), nil, longUserHex)
				check("whitespace_user_id", withSession(body(testModel, false), "   "), nil, "")
				check("no_session_source", body(testModel, false), nil, "")

				if stickyOn {
					// header:x-claude-code-session-id via claude-code-session sticky rule -> SetSessionCacheKey.
					check("short_cc_header", body(testModel, false), map[string]string{"x-claude-code-session-id": shortHdr}, shortHdr)
					check("long_cc_header", body(testModel, false), map[string]string{"x-claude-code-session-id": longHdr}, longHdrHex)
					// When both metadata.user_id and x-claude-code-session-id are present, body:metadata.user_id comes first.
					check("both_user_id_and_header", withSession(body(testModel, false), shortUser),
						map[string]string{"x-claude-code-session-id": shortHdr}, shortUser)
				}
			})
		}
	}
}
