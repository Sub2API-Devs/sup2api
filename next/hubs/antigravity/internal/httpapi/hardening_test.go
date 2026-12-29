package httpapi_test

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

const helloBody = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

func (m *mockGoogleUpstream) set(change func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change()
}

func (env *testHubEnv) addAccount(t *testing.T, name string, change func(*store.UpsertAccountInput)) *store.AccountWithKey {
	t.Helper()
	in := store.UpsertAccountInput{
		Name:           name,
		Email:          name + "@example.com",
		AccountProfile: store.AccountProfile{PlanType: "g1-ultra-tier", ProjectID: "proj-" + name},
		Tokens:         store.TokenPayload{AccessToken: "at_" + name, RefreshToken: "rt_" + name, ExpiresAt: time.Now().Add(time.Hour).Unix()},
	}
	if change != nil {
		change(&in)
	}
	acc, err := env.st.CreateOrUpdateOAuthAccount(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	env.eng.InvalidatePeerCache() // written behind the engine's back
	return acc
}

func (env *testHubEnv) view(t *testing.T, id int64) *store.AccountView {
	t.Helper()
	v, err := env.st.GetAccountViewByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (env *testHubEnv) putSettings(t *testing.T, doc map[string]any) {
	t.Helper()
	if st, _, raw := doJSON(t, http.MethodPut, env.srv.URL+"/api/v1/settings", env.adminKey, nil, doc); st != http.StatusOK {
		t.Fatalf("PUT /settings %v = %d %s", doc, st, raw)
	}
}

func (env *testHubEnv) generate(t *testing.T, key string) (int, http.Header, string) {
	t.Helper()
	st, hdr, raw := doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", key, nil, helloBody)
	return st, hdr, string(raw)
}

func (env *testHubEnv) stream(t *testing.T, key string) (int, string) {
	t.Helper()
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", key, nil, helloBody)
	return st, string(raw)
}

func (env *testHubEnv) reauthorize(t *testing.T, id int64) {
	t.Helper()
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, map[string]any{
		"account_id": id, "access_token": "at_reauthorized", "refresh_token": "", "raw_input": "",
	})
	if st != http.StatusOK {
		t.Fatalf("authorize account %d again = %d %s", id, st, raw)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting: %s", what)
}

// A refresh that is under way when the account is authorized again must not put its tokens over the new ones.
func TestRefreshInFlightDoesNotOverwriteReauthorization(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t, "/nonexistent/agy")
	acc := env.addAccount(t, "racer", func(in *store.UpsertAccountInput) { in.Tokens.ExpiresAt = time.Now().Add(-time.Hour).Unix() })
	started, release := make(chan struct{}, 4), make(chan struct{})
	env.upstream.set(func() { env.upstream.refreshStarted, env.upstream.refreshRelease = started, release })

	done := make(chan int, 1)
	go func() {
		st, _, _ := env.generate(t, acc.AccountAPIKey)
		done <- st
	}()
	<-started
	if _, err := env.st.CreateOrUpdateOAuthAccount(context.Background(), store.UpsertAccountInput{
		AccountID: acc.Account.ID, Tokens: store.TokenPayload{AccessToken: "at_new", RefreshToken: "rt_new", ExpiresAt: time.Now().Add(time.Hour).Unix()},
	}); err != nil {
		t.Fatal(err)
	}
	env.eng.OnAccountCredentialsUpdated(acc.Account.ID)
	close(release)
	<-done
	rt, err := env.st.GetAccountRuntime(context.Background(), acc.Account.ID)
	if err != nil || rt.Tokens.RefreshToken != "rt_new" || rt.Tokens.AccessToken != "at_new" {
		t.Fatalf("tokens after the late refresh: %+v, %v", rt.Tokens, err)
	}
	if v := env.view(t, acc.Account.ID); v.Status != store.StatusActive {
		t.Fatalf("status %q, want active", v.Status)
	}
}

// Shutdown waits until a rotated refresh token is stored: the former one is worthless by then.
func TestShutdownWaitsForRunningRefresh(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t, "/nonexistent/agy")
	acc := env.addAccount(t, "stopper", func(in *store.UpsertAccountInput) { in.Tokens.ExpiresAt = time.Now().Add(-time.Hour).Unix() })
	started, release := make(chan struct{}, 4), make(chan struct{})
	env.upstream.set(func() { env.upstream.refreshStarted, env.upstream.refreshRelease = started, release })
	go func() { _, _, _ = env.generate(t, acc.AccountAPIKey) }()
	<-started

	stopped := make(chan error, 1)
	go func() { stopped <- env.eng.Shutdown(context.Background()) }()
	select {
	case err := <-stopped:
		t.Fatalf("Shutdown returned during a refresh: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	rt, err := env.st.GetAccountRuntime(context.Background(), acc.Account.ID)
	if err != nil || rt.Tokens.RefreshToken != "rt_synth_fresh_token_12345" {
		t.Fatalf("refresh token after Shutdown: %q, %v", rt.Tokens.RefreshToken, err)
	}
}

// What a call brings back about an account counts only while the account is still the one it was made for, and a
// success never lifts what a parallel call has just found.
func TestLateResultsOfOneCall(t *testing.T) {
	t.Parallel()
	const banned = `{"error":{"message":"closed","details":[{"reason":"TOS_VIOLATION"}]}}`
	for name, tc := range map[string]struct {
		status    int
		body      string
		meanwhile func(env *testHubEnv, id int64)
		wantBan   string
		wantURL   string
	}{
		"ban of the former credentials": {
			status: 403, body: banned,
			meanwhile: func(env *testHubEnv, id int64) { env.reauthorize(t, id) },
		},
		"success before a ban": {
			meanwhile: func(env *testHubEnv, id int64) {
				_ = env.st.RecordAccountBanned(context.Background(), id, "TOS_VIOLATION", "", "banned", "banned", false)
			},
			wantBan: "TOS_VIOLATION",
		},
		"success before a verification": {
			meanwhile: func(env *testHubEnv, id int64) {
				_ = env.st.RecordVerificationRequired(context.Background(), id, "https://accounts.google.com/v", "verification_required: x", "x", false)
			},
			wantURL: "https://accounts.google.com/v",
		},
		"former credentials' success before a verification": {
			meanwhile: func(env *testHubEnv, id int64) {
				env.reauthorize(t, id)
				_ = env.st.RecordVerificationRequired(context.Background(), id, "https://accounts.google.com/v", "verification_required: x", "x", false)
			},
			wantURL: "https://accounts.google.com/v",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t, "/nonexistent/agy")
			acc := env.addAccount(t, "late", nil)
			started, release := make(chan struct{}, 4), make(chan struct{})
			env.upstream.set(func() {
				env.upstream.genStarted, env.upstream.genRelease = started, release
				if tc.status != 0 {
					env.upstream.genStatus, env.upstream.genBody = tc.status, tc.body
				}
			})
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _, _ = env.generate(t, acc.AccountAPIKey)
			}()
			<-started
			tc.meanwhile(env, acc.Account.ID)
			close(release)
			<-done
			v := env.view(t, acc.Account.ID)
			if v.BanCode != tc.wantBan || v.VerifyURL != tc.wantURL {
				t.Fatalf("ban_code %q verify_url %q, want %q %q", v.BanCode, v.VerifyURL, tc.wantBan, tc.wantURL)
			}
			if wantActive := tc.wantBan == "" && tc.wantURL == ""; (v.Status == store.StatusActive) != wantActive {
				t.Fatalf("status %q (%s)", v.Status, v.StatusReason)
			}
		})
	}
}

func gzipped(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(s))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sseText(t *testing.T, body string) (text string, finishes int) {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var frame struct {
			Candidates []struct {
				FinishReason string `json:"finishReason"`
				Content      struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			t.Fatalf("frame %q: %v", data, err)
		}
		for _, c := range frame.Candidates {
			if c.FinishReason != "" {
				finishes++
			}
			for _, p := range c.Content.Parts {
				text += p.Text
			}
		}
	}
	return text, finishes
}

func TestUTLSStreamOutcomes(t *testing.T) {
	t.Parallel()
	const (
		hello    = `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"Hello <iden"}]}}]}}` + "\n\n"
		stop     = `data: {"response":{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":" bye"}]}}]}}` + "\n\n"
		busy     = `data: {"error":{"code":503,"message":"backend busy"}}` + "\n\n"
		grpcBusy = `data: {"error":{"code":8,"status":"RESOURCE_EXHAUSTED","message":"slow down","details":[{"reason":"RATE_LIMIT_EXCEEDED"}]}}` + "\n\n"
		tos      = `data: {"error":{"code":403,"message":"closed","details":[{"reason":"TOS_VIOLATION"}]}}` + "\n\n"
	)
	for name, tc := range map[string]struct {
		raw      string
		gzip     bool
		status   int
		text     string
		finishes int
		contains string
		ban      string
		failed   bool // last_error is recorded
	}{
		"plain":                      {raw: hello + stop, status: 200, text: "Hello <iden bye", finishes: 1},
		"gzip":                       {raw: hello + stop, gzip: true, status: 200, text: "Hello <iden bye", finishes: 1},
		"no blank line at the end":   {raw: strings.TrimRight(hello+stop, "\n"), status: 200, text: "Hello <iden bye", finishes: 1},
		"finishReason missing":       {raw: hello, status: 200, text: "Hello <iden", finishes: 1},
		"error first":                {raw: busy, status: 503, contains: "backend busy", failed: true},
		"gRPC error first":           {raw: grpcBusy, status: 429, contains: "model_quota_exhausted", failed: true},
		"ban first":                  {raw: tos, status: 403, contains: "account_banned", ban: "TOS_VIOLATION", failed: true},
		"error after output":         {raw: hello + busy, status: 200, text: "Hello <iden", contains: "backend busy", failed: true},
		"ban after output":           {raw: hello + tos, status: 200, text: "Hello <iden", contains: "account_banned", ban: "TOS_VIOLATION", failed: true},
		"empty":                      {raw: "", status: 502, contains: "upstream_bad_gateway", failed: true},
		"nothing but usage":          {raw: "data: [DONE]\n\n", status: 502, contains: "upstream_bad_gateway", failed: true},
		"broken first event":         {raw: `data: {"response":{"cand`, status: 502, contains: "upstream_bad_gateway", failed: true},
		"broken event after output":  {raw: hello + `data: {"response":{"cand`, status: 200, text: "Hello <iden", contains: "upstream_bad_gateway", failed: true},
		"event larger than a buffer": {raw: `data: {"response":{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"` + strings.Repeat("x", 5<<20) + `"}]}}]}}` + "\n\n", status: 200, text: strings.Repeat("x", 5<<20), finishes: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t, "/nonexistent/agy")
			acc := env.addAccount(t, "streamer", nil)
			env.upstream.set(func() {
				env.upstream.streamRaw = []byte(tc.raw)
				if tc.gzip {
					env.upstream.streamRaw, env.upstream.streamEncoding = gzipped(t, tc.raw), "gzip"
				}
			})
			st, body := env.stream(t, acc.AccountAPIKey)
			if st != tc.status || !strings.Contains(body, tc.contains) {
				t.Fatalf("stream = %d %.400s", st, body)
			}
			if st == http.StatusOK {
				text, finishes := sseText(t, body)
				if text != tc.text || finishes != tc.finishes {
					t.Fatalf("text %.80q with %d finishReason, want %.80q with %d", text, finishes, tc.text, tc.finishes)
				}
			}
			v := env.view(t, acc.Account.ID)
			if v.BanCode != tc.ban || (v.LastError != "") != tc.failed || v.TotalRequests != 1 {
				t.Fatalf("recorded ban_code %q last_error %q requests %d", v.BanCode, v.LastError, v.TotalRequests)
			}
		})
	}
}

func TestEgressPoliciesStopCallsBeforeTheUpstream(t *testing.T) {
	t.Parallel()
	socks := startLocalSOCKS5Forwarder(t)
	setEgress := func(env *testHubEnv, id int64, ip, org string) {
		if err := env.st.UpdateAccountEgressJSON(context.Background(), id, fmt.Sprintf(`{"ip":%q,"org":%q,"checked_at":"2026-12-29T00:00:00Z"}`, ip, org)); err != nil {
			t.Fatal(err)
		}
		env.eng.InvalidatePeerCache()
	}
	for name, tc := range map[string]struct {
		setting string
		proxy   bool
		arrange func(env *testHubEnv, self, peer int64)
		retry   string
	}{
		"require_proxy": {setting: "require_proxy", retry: "120", arrange: func(*testHubEnv, int64, int64) {}},
		"shared IP": {setting: "block_shared_egress", retry: "300", arrange: func(env *testHubEnv, self, peer int64) {
			setEgress(env, self, "198.51.100.7", "")
			setEgress(env, peer, "198.51.100.7", "")
		}},
		"shared proxy": {setting: "block_shared_egress", proxy: true, retry: "300", arrange: func(*testHubEnv, int64, int64) {}},
		"exit of a banned account": {setting: "block_tainted_ip", retry: "600", arrange: func(env *testHubEnv, self, peer int64) {
			setEgress(env, self, "198.51.100.7", "")
			setEgress(env, peer, "198.51.100.7", "")
			banThroughCall(t, env, peer)
			// Its exit stays known after the account is gone.
			if st, _, raw := doJSON(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/accounts/%d", env.srv.URL, peer), env.adminKey, nil, nil); st != http.StatusOK {
				t.Fatalf("DELETE = %d %s", st, raw)
			}
		}},
		"datacenter": {setting: "block_datacenter_asn", retry: "600", arrange: func(env *testHubEnv, self, _ int64) {
			setEgress(env, self, "203.0.113.5", "AS16276 OVH SAS")
		}},
		"same /24": {setting: "block_same_subnet24", retry: "300", arrange: func(env *testHubEnv, self, peer int64) {
			setEgress(env, self, "198.51.100.7", "")
			setEgress(env, peer, "198.51.100.8", "")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t, "/nonexistent/agy")
			withProxy := func(in *store.UpsertAccountInput) {
				if tc.proxy {
					in.ProxyURL = "socks5h://user:pass@" + socks
				}
			}
			self, peer := env.addAccount(t, "self", withProxy), env.addAccount(t, "peer", withProxy)
			tc.arrange(env, self.Account.ID, peer.Account.ID)
			if st, _, body := env.generate(t, self.AccountAPIKey); st != http.StatusOK {
				t.Fatalf("with the policy off = %d %s", st, body)
			}
			env.putSettings(t, map[string]any{tc.setting: true})
			before := env.upstream.genCalls.Load()
			st, hdr, body := env.generate(t, self.AccountAPIKey)
			if st != http.StatusBadGateway || !strings.Contains(body, `"proxy_error"`) || hdr.Get("Retry-After") != tc.retry {
				t.Fatalf("generate = %d retry %q %s", st, hdr.Get("Retry-After"), body)
			}
			if st, body := env.stream(t, self.AccountAPIKey); st != http.StatusBadGateway || !strings.Contains(body, `"proxy_error"`) {
				t.Fatalf("stream = %d %s", st, body)
			}
			if got := env.upstream.genCalls.Load(); got != before {
				t.Fatalf("%d calls reached the upstream", got-before)
			}
			if v := env.view(t, self.Account.ID); v.Status != store.StatusActive {
				t.Fatalf("the policy changed the account to %q", v.Status)
			}
			usageStatus, _, raw := doJSON(t, http.MethodGet, env.srv.URL+"/api/v1/account/usage", self.AccountAPIKey, nil, nil)
			if tc.setting == "require_proxy" && usageStatus != http.StatusBadGateway {
				t.Fatalf("usage without a proxy = %d %s", usageStatus, raw)
			}
			if tc.setting != "require_proxy" && !strings.Contains(string(raw), `"preflight_blocked":true`) {
				t.Fatalf("usage = %d %s", usageStatus, raw)
			}
		})
	}
}

func banThroughCall(t *testing.T, env *testHubEnv, id int64) {
	t.Helper()
	var status int
	var body string
	env.upstream.set(func() {
		status, body = env.upstream.genStatus, env.upstream.genBody
		env.upstream.genStatus, env.upstream.genBody = 403, `{"error":{"message":"closed","details":[{"reason":"TOS_VIOLATION"}]}}`
	})
	key, err := env.st.RevealAccountAPIKey(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if st, _, raw := env.generate(t, key); st != http.StatusForbidden || !strings.Contains(raw, "account_banned") {
		t.Fatalf("banned call = %d %s", st, raw)
	}
	env.upstream.set(func() { env.upstream.genStatus, env.upstream.genBody = status, body })
}

func TestProxyBindingChecksSharedExit(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t, "/nonexistent/agy")
	const proxy = "socks5h://user:pass@192.0.2.10:1080"
	env.addAccount(t, "owner", func(in *store.UpsertAccountInput) { in.ProxyURL = proxy })
	other := env.addAccount(t, "other", nil)
	env.putSettings(t, map[string]any{"block_shared_egress": true})
	for _, call := range []struct {
		method, path, key string
		body              map[string]any
	}{
		{http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", other.Account.ID), env.adminKey, map[string]any{"proxy_url": proxy}},
		{http.MethodPatch, "/api/v1/account/self", other.AccountAPIKey, map[string]any{"proxy_url": proxy}},
		{http.MethodPost, "/api/v1/accounts/import", env.adminKey, map[string]any{"account_id": other.Account.ID, "proxy_url": proxy, "raw_input": "1//0gSomeSyntheticRefreshToken0001"}},
	} {
		st, _, raw := doJSON(t, call.method, env.srv.URL+call.path, call.key, nil, call.body)
		if st != http.StatusConflict || !strings.Contains(string(raw), "proxy_shared") {
			t.Errorf("%s %s = %d %s", call.method, call.path, st, raw)
		}
	}
	if v := env.view(t, other.Account.ID); v.HasProxy {
		t.Error("the refused proxy was stored")
	}
}

// authorize runs a whole Google authorization started with body, and returns the answer to the exchange.
func (env *testHubEnv) authorize(t *testing.T, body map[string]any) (int, string) {
	t.Helper()
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/start", env.adminKey, nil, body)
	var doc struct {
		Data struct {
			SessionID    string `json:"session_id"`
			AuthorizeURL string `json:"authorize_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || st != http.StatusOK {
		t.Fatalf("start = %d %s", st, raw)
	}
	_, query, _ := strings.Cut(doc.Data.AuthorizeURL, "?")
	q, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/exchange", env.adminKey, nil, map[string]any{
		"session_id": doc.Data.SessionID, "callback_url": "http://localhost:8085/callback?code=c1&state=" + url.QueryEscape(q.Get("state")),
	})
	return st, string(raw)
}

// block_shared_egress keeps a proxy to one Google account, which may itself be authorized again through it: whose proxy
// it is shows only once Google has named the account.
func TestSharedExitPolicyKnowsTheSameGoogleAccount(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t, "/nonexistent/agy")
	proxy := "socks5h://user:pass@" + startLocalSOCKS5Forwarder(t)
	owner := env.addAccount(t, "owner", func(in *store.UpsertAccountInput) { in.SubjectID, in.ProxyURL = "sub-owner", proxy })
	other := env.addAccount(t, "other", func(in *store.UpsertAccountInput) { in.SubjectID = "sub-other" })
	env.putSettings(t, map[string]any{"block_shared_egress": true})

	importWith := func(body map[string]any, hdr map[string]string) (int, string) {
		body["raw_input"] = "1//0gSomeSyntheticRefreshToken0001"
		st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, hdr, body)
		return st, string(raw)
	}
	for name, onboard := range map[string]func(map[string]any) (int, string){
		"import": func(body map[string]any) (int, string) { return importWith(body, nil) },
		"oauth":  func(body map[string]any) (int, string) { return env.authorize(t, body) },
	} {
		for subject, want := range map[string]int{"sub-owner": http.StatusOK, "sub-other": http.StatusConflict, "sub-new": http.StatusConflict} {
			env.upstream.set(func() { env.upstream.subjectID = subject })
			st, raw := onboard(map[string]any{"proxy_url": proxy})
			if st != want || (want == http.StatusConflict) != strings.Contains(raw, "proxy_shared") {
				t.Errorf("%s of %s = %d %s, want %d", name, subject, st, raw, want)
			}
		}
	}

	// Without a proxy in the request the account keeps its own.
	env.upstream.set(func() { env.upstream.subjectID = "sub-owner" })
	if st, raw := importWith(map[string]any{}, nil); st != http.StatusOK {
		t.Errorf("import without a proxy = %d %s", st, raw)
	}
	// A caller that means another account must not end up with this one.
	wrong := map[string]string{identity.Identity.HeaderVerifyKeyHash(): crypto.HashToken(other.AccountAPIKey)}
	if st, raw := importWith(map[string]any{}, wrong); st != http.StatusConflict || strings.Contains(raw, "proxy_shared") {
		t.Errorf("import with the key hash of another account = %d %s", st, raw)
	}

	ctx := context.Background()
	if _, total, err := env.st.ListAccounts(ctx, store.ListAccountsFilter{Page: 1, PageSize: 10}); err != nil || total != 2 {
		t.Fatalf("%d accounts, %v", total, err)
	}
	rt, err := env.st.GetAccountRuntime(ctx, owner.Account.ID)
	if err != nil || rt.Tokens.RefreshToken != "rt_synth_fresh_token_12345" || rt.ProxyURL != proxy {
		t.Fatalf("owner after its re-imports: %+v, %v", rt, err)
	}
	if v := env.view(t, other.Account.ID); v.HasProxy {
		t.Error("the refused proxy was stored")
	}
}

// verify_egress_on_login inspects the exit of an unnamed account before its credentials go to Google. Only what depends
// on whose account it is waits for Google's answer.
func TestLoginEgressIsCheckedBeforeGoogle(t *testing.T) {
	t.Parallel()
	proxy := "socks5h://user:pass@" + startLocalSOCKS5Forwarder(t)
	owns := func(t *testing.T, env *testHubEnv, name string) int64 {
		acc := env.addAccount(t, name, func(in *store.UpsertAccountInput) { in.SubjectID, in.ProxyURL = "sub-"+name, proxy })
		if err := env.st.UpdateAccountEgressJSON(context.Background(), acc.Account.ID, `{"ip":"198.51.100.25","checked_at":"2026-12-29T00:00:00Z"}`); err != nil {
			t.Fatal(err)
		}
		env.eng.InvalidatePeerCache()
		return acc.Account.ID
	}
	for name, tc := range map[string]struct {
		block      []string
		org        string
		owners     []string
		banned     bool
		subject    string
		status     int
		tokenCalls int32
	}{
		"datacenter":                      {block: []string{"block_datacenter_asn"}, org: "AS16276 OVH SAS", subject: "sub-new", status: 409},
		"datacenter, own proxy":           {block: []string{"block_datacenter_asn"}, org: "AS16276 OVH SAS", owners: []string{"owner"}, subject: "sub-owner", status: 409},
		"proxy of a banned account":       {block: []string{"block_tainted_ip"}, owners: []string{"owner"}, banned: true, subject: "sub-new", status: 409},
		"proxy of two accounts":           {block: []string{"block_shared_egress"}, owners: []string{"owner", "second"}, subject: "sub-owner", status: 409},
		"own proxy":                       {block: []string{"block_shared_egress", "block_same_subnet24", "block_tainted_ip"}, owners: []string{"owner"}, subject: "sub-owner", status: 200, tokenCalls: 1},
		"proxy of another account":        {block: []string{"block_shared_egress"}, owners: []string{"owner"}, subject: "sub-new", status: 409, tokenCalls: 1},
		"/24 of the proxy's only account": {block: []string{"block_same_subnet24"}, owners: []string{"owner"}, subject: "sub-new", status: 409, tokenCalls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t, "/nonexistent/agy")
			for _, owner := range tc.owners {
				id := owns(t, env, owner)
				if tc.banned {
					banThroughCall(t, env, id)
				}
			}
			env.upstream.set(func() {
				env.upstream.subjectID, env.upstream.egressOrg = tc.subject, cmp.Or(tc.org, env.upstream.egressOrg)
			})
			settings := map[string]any{"verify_egress_on_login": true}
			for _, key := range tc.block {
				settings[key] = true
			}
			env.putSettings(t, settings)
			st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, map[string]any{"proxy_url": proxy, "raw_input": "1//0gSomeSyntheticRefreshToken0001"})
			if calls := env.upstream.refreshCalls.Load(); st != tc.status || calls != tc.tokenCalls {
				t.Fatalf("import = %d with %d token calls, want %d with %d: %s", st, calls, tc.status, tc.tokenCalls, raw)
			}
			if st, raw := env.authorize(t, map[string]any{"proxy_url": proxy}); st != tc.status || env.upstream.refreshCalls.Load() != 2*tc.tokenCalls {
				t.Fatalf("authorization = %d with %d token calls in all: %s", st, env.upstream.refreshCalls.Load(), raw)
			}
			if _, total, err := env.st.ListAccounts(context.Background(), store.ListAccountsFilter{Page: 1, PageSize: 10}); err != nil || total != int64(len(tc.owners)) {
				t.Fatalf("%d accounts, %v", total, err)
			}
		})
	}
}

func TestCompletedCallRefreshesOldQuota(t *testing.T) {
	t.Parallel()
	env := setupTestHubWithOptions(t, "/nonexistent/agy", hubOptions{lazyQuotaDelay: time.Millisecond})
	acc := env.addAccount(t, "lazy", nil)
	if st, _, body := env.generate(t, acc.AccountAPIKey); st != http.StatusOK {
		t.Fatalf("generate = %d %s", st, body)
	}
	want := time.Date(2027, 1, 5, 12, 34, 56, 0, time.UTC).Unix()
	eventually(t, "weekly_reset_unix is stored", func() bool { return env.view(t, acc.Account.ID).WeeklyResetUnix == want })
}

func TestOnboardingAccountWaitingForVerification(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status        int
		body, wantURL string
	}{
		"free tier beside it": {200, `{"currentTier":{"id":"free-tier"},"ineligibleTiers":[{"reasonCode":"VALIDATION_REQUIRED","validationUrl":"https://accounts.google.com/verify"}]}`, "https://accounts.google.com/verify"},
		"no URL":              {403, `{"error":{"message":"Verify your account","details":[{"reason":"VALIDATION_REQUIRED"}]}}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t, "/nonexistent/agy")
			env.upstream.set(func() { env.upstream.loadCAStatus, env.upstream.loadCABody = tc.status, tc.body })
			st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, map[string]any{"raw_input": "1//0gSomeSyntheticRefreshToken0001"})
			var doc struct {
				Data struct {
					Account struct {
						ID int64 `json:"id"`
					} `json:"account"`
				} `json:"data"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil || st != http.StatusOK {
				t.Fatalf("import = %d %s", st, raw)
			}
			v := env.view(t, doc.Data.Account.ID)
			if v.Status != store.StatusError || !strings.HasPrefix(v.StatusReason, "verification_required") || v.VerifyURL != tc.wantURL {
				t.Fatalf("stored %q %q %q", v.Status, v.StatusReason, v.VerifyURL)
			}
			// A completed call is no proof of the verification; a probe is.
			if st, _, body := env.generate(t, mustKey(t, env, v.ID)); st != http.StatusOK {
				t.Fatalf("generate = %d %s", st, body)
			}
			if v := env.view(t, v.ID); v.Status != store.StatusError {
				t.Fatalf("an ordinary call made it %q", v.Status)
			}
		})
	}
}

func mustKey(t *testing.T, env *testHubEnv, id int64) string {
	t.Helper()
	key, err := env.st.RevealAccountAPIKey(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestOnboardingTargets(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t, "/nonexistent/agy")
	ctx := context.Background()
	importAs := func(body map[string]any) (int, string) {
		body["raw_input"] = "1//0gSomeSyntheticRefreshToken0001"
		st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, body)
		return st, string(raw)
	}
	// The same Google account twice is one account.
	if st, raw := importAs(map[string]any{}); st != http.StatusOK {
		t.Fatalf("import = %d %s", st, raw)
	}
	if st, raw := importAs(map[string]any{}); st != http.StatusOK {
		t.Fatalf("second import = %d %s", st, raw)
	}
	if _, total, err := env.st.ListAccounts(ctx, store.ListAccountsFilter{Page: 1, PageSize: 10}); err != nil || total != 1 {
		t.Fatalf("%d accounts, %v", total, err)
	}

	target := env.addAccount(t, "target", func(in *store.UpsertAccountInput) { in.ProxyURL = "socks5h://user:pass@127.0.0.1:1" })
	other := env.addAccount(t, "other", nil)
	if st, raw := importAs(map[string]any{"account_api_key": "agh_ak_unknown", "account_id": target.Account.ID}); st != http.StatusNotFound {
		t.Errorf("unknown key = %d %s", st, raw)
	}
	if st, raw := importAs(map[string]any{"account_api_key": target.AccountAPIKey, "account_id": other.Account.ID}); st != http.StatusBadRequest {
		t.Errorf("key and ID of two accounts = %d %s", st, raw)
	}
	if st, raw := importAs(map[string]any{"remote_account_id": target.Account.ID, "account_id": other.Account.ID}); st != http.StatusBadRequest {
		t.Errorf("two IDs = %d %s", st, raw)
	}
	// Named by its key alone, the account is still authorized through its own proxy, which refuses here.
	before := env.upstream.refreshCalls.Load()
	if st, raw := importAs(map[string]any{"account_api_key": target.AccountAPIKey}); st != http.StatusServiceUnavailable {
		t.Errorf("import through a dead proxy = %d %s", st, raw)
	}
	if env.upstream.refreshCalls.Load() != before {
		t.Error("the refresh token went out without the account's proxy")
	}
}

const fakeAgyExpiringTokenScript = `#!/usr/bin/env python3
import json, os, sys
tok_path = os.path.join(os.environ["HOME"], ".gemini", "antigravity-cli", "antigravity-oauth-token")
def token():
    with open(tok_path) as f:
        return json.load(f)["token"]["access_token"]
def send(m):
    print(json.dumps(dict(m, jsonrpc="2.0")), flush=True)
if sys.argv[1:3] == ["-p", "/usage"]:
    if token().startswith("stale"):
        sys.exit("rpc error: UNAUTHENTICATED: invalid authentication credentials")
    print(json.dumps({"command": {"data": {"groups": [{"displayName": "Gemini", "buckets": [{"window": "5h", "remainingFraction": 0.5, "resetTime": "2030-01-01T00:00:00Z"}]}]}}}))
    sys.exit(0)
seq = 0
for line in sys.stdin:
    msg = json.loads(line)
    mid, method = msg.get("id"), msg.get("method", "")
    if method == "session/prompt":
        if token().startswith("stale"):
            send({"id": mid, "error": {"code": -32000, "message": "UNAUTHENTICATED: invalid authentication credentials"}})
            continue
        send({"method": "session/update", "params": {"sessionId": msg["params"]["sessionId"], "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "AT=" + token()}}}})
        send({"id": mid, "result": {"stopReason": "end_turn", "usage": {"inputTokens": 1, "outputTokens": 1}}})
    elif method == "session/new":
        seq += 1
        send({"id": mid, "result": {"sessionId": "sess_401_%06d" % seq, "configOptions": [{"id": "model", "currentValue": "gemini-2.5-flash", "options": [{"value": "gemini-2.5-flash"}]}]}})
    elif mid is not None:
        send({"id": mid, "result": {"protocolVersion": 1}})
`

// An access token that Google refuses before its time is refreshed once for all waiting calls, which then succeed.
func TestACPUnauthorizedIsRefreshedAndReplayed(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte(fakeAgyExpiringTokenScript), 0o755); err != nil {
		t.Fatal(err)
	}
	env := setupTestHub(t, bin)
	env.putSettings(t, map[string]any{"upstream_engine": "acp", "agy_bin": bin})
	stale := func(in *store.UpsertAccountInput) { in.Tokens.AccessToken = "stale_" + in.Name }

	acc := env.addAccount(t, "generate", stale)
	if st, _, body := env.generate(t, acc.AccountAPIKey); st != http.StatusOK || !strings.Contains(body, "AT=at_synth_fresh_token_12345") {
		t.Fatalf("generate = %d %s", st, body)
	}
	if got := env.upstream.refreshCalls.Load(); got != 1 {
		t.Fatalf("%d refreshes, want 1", got)
	}
	acc = env.addAccount(t, "stream", stale)
	if st, body := env.stream(t, acc.AccountAPIKey); st != http.StatusOK || !strings.Contains(body, "AT=at_synth_fresh_token_12345") {
		t.Fatalf("stream = %d %s", st, body)
	}
	acc = env.addAccount(t, "usage", stale)
	if st, _, raw := doJSON(t, http.MethodGet, env.srv.URL+"/api/v1/account/usage", acc.AccountAPIKey, nil, nil); st != http.StatusOK {
		t.Fatalf("usage = %d %s", st, raw)
	}
	if v := env.view(t, acc.Account.ID); v.Status != store.StatusActive {
		t.Fatalf("status %q (%s)", v.Status, v.StatusReason)
	}
	acc = env.addAccount(t, "revoked", func(in *store.UpsertAccountInput) {
		in.Tokens.AccessToken, in.Tokens.RefreshToken = "stale_x", "rt_revoked"
	})
	if st, _, body := env.generate(t, acc.AccountAPIKey); st != http.StatusUnauthorized {
		t.Fatalf("revoked = %d %s", st, body)
	}
	if v := env.view(t, acc.Account.ID); v.Status != store.StatusAuthExpired {
		t.Fatalf("revoked account is %q", v.Status)
	}
}

func TestHealthzNamesTheChannelInUse(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t, "/nonexistent/agy")
	st, _, raw := doJSON(t, http.MethodGet, env.srv.URL+"/healthz", "", nil, nil)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	want := map[string]any{"status": "ok", "db_healthy": true, "valkey_healthy": true, "bridge_healthy": true, "effective_engine": "utls", "agy_available": false}
	if st != http.StatusOK || fmt.Sprint(doc) != fmt.Sprint(want) {
		t.Fatalf("healthz = %d %s", st, raw)
	}
}

// Two changes at once both last: neither writes back what the other has replaced.
func TestSettingsChangesAtOnce(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t, "/nonexistent/agy")
	docs := []map[string]any{
		{"block_shared_egress": true}, {"block_tainted_ip": true}, {"block_datacenter_asn": true}, {"block_same_subnet24": true},
		{"session_recycle_turns": 77}, {"utls_profile": "chrome"},
	}
	done := make(chan int, len(docs))
	for _, doc := range docs {
		go func() {
			st, _, _ := doJSON(t, http.MethodPut, env.srv.URL+"/api/v1/settings", env.adminKey, nil, doc)
			done <- st
		}()
	}
	for range docs {
		if st := <-done; st != http.StatusOK {
			t.Errorf("PUT /settings = %d", st)
		}
	}
	stored, err := env.st.GetHubSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	live, _ := json.Marshal(env.eng.Settings())
	for _, doc := range docs {
		for key, want := range doc {
			for where, raw := range map[string][]byte{"stored": stored, "live": live} {
				var got map[string]any
				_ = json.Unmarshal(raw, &got)
				if fmt.Sprint(got[key]) != fmt.Sprint(want) {
					t.Errorf("%s %s = %v, want %v", where, key, got[key], want)
				}
			}
		}
	}
}
