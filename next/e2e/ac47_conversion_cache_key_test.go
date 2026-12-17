package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// AC47: a converted request carries the session value of the sticky rule
// as its cache key (CONTRACTS §169), and Claude Code's billing header block
// does not reach another upstream.
//
//   - /v1/messages to an openai account (converted to Chat, the best target
//     of the type): the upstream sees prompt_cache_key = metadata.user_id,
//     its SHA-256 when longer than 64 characters, the same on every turn;
//     none without user_id.
//   - /v1/messages to a codex account (converted to Responses): the codex
//     plugin derives its own prompt_cache_key from the one it receives
//     ("pck:" branch), so the upstream key is stable across turns, follows
//     the user_id and not the content, and equals the key a chat client's
//     own prompt_cache_key of the same value gets (kept by the conversion).
//   - The x-anthropic-billing-header system block is left out, the rest of
//     the system prompt kept.
//   - The turns of one session stay on one account.
func TestConversionCacheKey(t *testing.T) {
	e := Setup(t)
	e.RequireAdmin()
	admin := e.Admin()
	e.ensureSticky(admin)
	m := e.Mock()

	// Claude Code's user_id is longer than 64 characters.
	long := fmt.Sprintf(`{"device_id":"%s","account_uuid":"","session_id":"%s"}`, strings.Repeat("d", 64), e.Name("s"))
	short := "user_" + e.RunID + "_session_short"
	const header = "x-anthropic-billing-header: cc_version=2.1.0.abc; cc_entrypoint=cli; cch="
	// Claude Code's cch changes with every request.
	billingSystem := func() any {
		return []any{
			map[string]any{"type": "text", "text": header + e.Name("cch") + ";"},
			map[string]any{"type": "text", "text": "You are Claude Code, e2e system A."},
			map[string]any{"type": "text", "text": "e2e system B.", "cache_control": map[string]any{"type": "ephemeral"}},
		}
	}
	expectNoBillingHeader := func(t *testing.T, calls []MockRequest) {
		t.Helper()
		for i, r := range calls {
			if strings.Contains(r.Body, "x-anthropic-billing-header") || strings.Contains(r.Body, "cch=") {
				t.Fatalf("turn %d: billing header reached the upstream: %s", i, r.Body)
			}
			if !strings.Contains(r.Body, "e2e system A.") || !strings.Contains(r.Body, "e2e system B.") {
				t.Fatalf("turn %d: system prompt lost: %s", i, r.Body)
			}
		}
	}

	t.Run("openai account, messages to chat", func(t *testing.T) {
		e := e.With(t)
		k := fmt.Sprintf("sk-oa-cachekey-%s-%d", e.RunID, nextSeq())
		tn := e.singleAccount(admin, "grp-cachekey-oa", AccountSpec{PluginKey: OpenAIPlugin, Type: APIKeyType, APIKey: k}, k, "gpt", "cachekey")
		e.enableProtocols(admin, tn.Accounts[0].ID, tn.Model, "openai.chat", "openai.responses", "anthropic.messages")
		turns := func(t *testing.T, session string, system func() any) []MockRequest {
			return e.With(t).cacheKeyTurns(m, tn, session, system, "/v1/chat/completions")
		}
		sum := sha256.Sum256([]byte(long))
		t.Run("long user_id as its sha256, the same every turn", func(t *testing.T) {
			expectCacheKey(t, turns(t, long, nil), hex.EncodeToString(sum[:]))
		})
		t.Run("short user_id as it is", func(t *testing.T) {
			expectCacheKey(t, turns(t, short, nil), short)
		})
		t.Run("no user_id, no key", func(t *testing.T) {
			expectCacheKey(t, turns(t, "", nil), "")
		})
		t.Run("billing header left out", func(t *testing.T) {
			calls := turns(t, short, billingSystem)
			expectNoBillingHeader(t, calls)
			expectCacheKey(t, calls, short)
			t.Logf("system to the upstream: %s", gjson.Get(calls[0].Body, "messages.0").Raw)
		})
	})

	t.Run("codex account, messages to responses", func(t *testing.T) {
		e := e.With(t)
		tn := e.codexCacheKeyTenant(admin, "grp-cachekey-codex", 1)
		turns := func(t *testing.T, session string, system func() any, prompt ...string) []MockRequest {
			return e.With(t).cacheKeyTurns(m, tn, session, system, codexResponsesPath, prompt...)
		}
		same := e.Name("same")
		var longKey string
		t.Run("long user_id: one key every turn", func(t *testing.T) {
			longKey = stableCacheKey(t, turns(t, long, nil, same))
		})
		t.Run("the key follows the user_id, not the content", func(t *testing.T) {
			// Another conversation (other prompts) of the same user_id ...
			if got := stableCacheKey(t, turns(t, long, nil)); got != longKey {
				t.Fatalf("same user_id, other content: key %s, want %s", got, longKey)
			}
			// ... and the same prompts under another user_id.
			if got := stableCacheKey(t, turns(t, long+"-other", nil, same)); got == longKey {
				t.Fatalf("another user_id got the same key %s", got)
			}
		})
		var shortKey string
		t.Run("short user_id: one key every turn", func(t *testing.T) {
			shortKey = stableCacheKey(t, turns(t, short, nil))
			if shortKey == longKey {
				t.Fatalf("two user_ids share key %s", shortKey)
			}
		})
		t.Run("chat client's own prompt_cache_key is kept", func(t *testing.T) {
			// The plugin derives its key from the prompt_cache_key it gets:
			// a chat request with prompt_cache_key = short reaches the
			// upstream with the key of /v1/messages user_id = short.
			mark := m.Mark(t)
			body := ChatBody(tn.Model, "own key "+e.Name("p"), false)
			body["prompt_cache_key"] = short
			if g := e.With(t).OpenAI(tn.APIKey, "/v1/chat/completions", body); g.Status != 200 {
				t.Fatalf("chat: HTTP %d %s", g.Status, g.Body)
			}
			calls := codexCalls(mockCallsOf(t, m, mark, tn.Accounts[0].Key))
			if len(calls) != 1 {
				t.Fatalf("upstream calls %+v, want one", calls)
			}
			if got := gjson.Get(calls[0].Body, "prompt_cache_key").String(); got != shortKey {
				t.Fatalf("chat with prompt_cache_key %q reached the upstream with %q, want %q", short, got, shortKey)
			}
			t.Logf("chat prompt_cache_key=%s -> upstream %s", short, shortKey)
		})
		t.Run("no user_id: the plugin's content anchor, stable though cch changes", func(t *testing.T) {
			key := stableCacheKey(t, turns(t, "", billingSystem))
			if key == longKey || key == shortKey {
				t.Fatalf("a request without user_id got a session's key %s", key)
			}
		})
		t.Run("billing header left out", func(t *testing.T) {
			calls := turns(t, short, billingSystem)
			expectNoBillingHeader(t, calls)
			if got := stableCacheKey(t, calls); got != shortKey {
				t.Fatalf("billing header changed the key: %s, want %s", got, shortKey)
			}
			t.Logf("instructions to the upstream: %s", gjson.Get(calls[0].Body, "instructions").Raw)
		})
	})

	t.Run("two codex accounts: a session stays on one", func(t *testing.T) {
		e := e.With(t)
		tn := e.codexCacheKeyTenant(admin, "grp-cachekey-two", 2)
		used := map[string]int{}
		for s := 0; s < 4; s++ {
			session := fmt.Sprintf(`{"device_id":"%s","session_id":"%s-%d"}`, strings.Repeat("e", 64), e.RunID, s)
			calls := e.cacheKeyTurns(m, tn, session, nil, codexResponsesPath)
			stableCacheKey(t, calls)
			for _, c := range calls[1:] {
				if c.Key() != calls[0].Key() {
					t.Fatalf("session %d spread over accounts: %s, %s", s, calls[0].Key(), c.Key())
				}
			}
			used[calls[0].Key()]++
		}
		t.Logf("sessions per account: %v", used)
	})
}

// codexResponsesPath is the Codex backend's Responses endpoint.
const codexResponsesPath = "/backend-api/codex/responses"

// codexCacheKeyTenant is a group of n codex_oauth accounts behind the mock
// as their proxy, taking /v1/messages and /v1/chat/completions converted.
func (e *Env) codexCacheKeyTenant(admin *Session, name string, n int) *Tenant {
	e.T.Helper()
	e.EnsurePlugin(admin, "codex", "")
	tn := e.newTenantShell(admin, e.Name(name), 1, "20")
	tn.Model = e.RunModelOf(admin, "gpt", "cachekey")
	for i := 0; i < n; i++ {
		k := fmt.Sprintf("at-cachekey-%s-%d", e.RunID, nextSeq())
		a := tn.addAccount(e, admin, AccountSpec{PluginKey: "codex", Type: "codex_oauth", Credentials: codexCreds(k),
			Extra: map[string]any{"proxy_url": e.MockInternalURL}}, k)
		e.enableProtocols(admin, a.ID, tn.Model, "openai.responses", "anthropic.messages", "openai.chat")
	}
	return tn
}

// cacheKeyTurns sends a three-turn /v1/messages conversation (the history
// grows every turn, the second turn streams) with metadata.user_id session
// ("" = none), the system system returns (nil = none; called every turn)
// and prompts tagged with prompt[0] (default a new name). It returns the
// one upstream request of each turn, required on path.
func (e *Env) cacheKeyTurns(m *Mock, tn *Tenant, session string, system func() any, path string, prompt ...string) []MockRequest {
	t := e.T
	t.Helper()
	tag := e.Name("p")
	if len(prompt) > 0 {
		tag = prompt[0]
	}
	history := []any{}
	var out []MockRequest
	for i := 0; i < 3; i++ {
		history = append(history, map[string]any{"role": "user", "content": fmt.Sprintf("turn %d %s", i, tag)})
		body := map[string]any{"model": tn.Model, "max_tokens": 64, "stream": i == 1, "messages": history}
		if session != "" {
			body["metadata"] = map[string]any{"user_id": session}
		}
		if system != nil {
			body["system"] = system()
		}
		mark := m.Mark(t)
		e.MustMessages(tn.APIKey, body, nil)
		var calls []MockRequest
		for k := range tn.AccountKeys() {
			calls = append(calls, codexCalls(mockCallsOf(t, m, mark, k))...)
		}
		if len(calls) != 1 || calls[0].Path != path {
			t.Fatalf("turn %d: upstream calls %+v, want one on %s", i, calls, path)
		}
		out = append(out, calls[0])
		history = append(history, map[string]any{"role": "assistant", "content": fmt.Sprintf("ok %d", i)})
	}
	return out
}

// codexCalls drops the codex helper's own reads (the workspace routing
// check) and WebSocket handshakes: what is left are the model requests.
func codexCalls(calls []MockRequest) []MockRequest {
	var out []MockRequest
	for _, r := range calls {
		if r.Method == http.MethodPost || r.Method == "WS" {
			out = append(out, r)
		}
	}
	return out
}

// expectCacheKey requires prompt_cache_key want ("" = none) on every call.
func expectCacheKey(t *testing.T, calls []MockRequest, want string) {
	t.Helper()
	for i, c := range calls {
		got := gjson.Get(c.Body, "prompt_cache_key")
		if got.String() != want || got.Exists() != (want != "") {
			t.Fatalf("turn %d: prompt_cache_key %s, want %q; body %s", i, got.Raw, want, c.Body)
		}
		t.Logf("turn %d %s via %s: prompt_cache_key=%s", i, c.Path, c.Key(), got.Raw)
	}
}

// stableCacheKey requires one non-empty prompt_cache_key on every call and
// returns it.
func stableCacheKey(t *testing.T, calls []MockRequest) string {
	t.Helper()
	k := gjson.Get(calls[0].Body, "prompt_cache_key").String()
	if k == "" {
		t.Fatalf("no prompt_cache_key: %s", calls[0].Body)
	}
	expectCacheKey(t, calls, k)
	return k
}

// ensureSticky turns sticky sessions on (they are on by default) and
// restores the setting when the test ends.
func (e *Env) ensureSticky(admin *Session) {
	e.T.Helper()
	if admin.OK(e.T, http.MethodGet, "/settings/sticky", nil).Get("enabled").Bool() {
		return
	}
	e.T.Log("sticky sessions were off: turning them on for the test")
	admin.OK(e.T, http.MethodPut, "/settings/sticky", map[string]any{"enabled": true})
	e.T.Cleanup(func() { admin.OK(e.T, http.MethodPut, "/settings/sticky", map[string]any{"enabled": false}) })
}
