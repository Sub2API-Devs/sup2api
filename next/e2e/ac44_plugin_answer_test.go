package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

// AC 44: an account type whose plugin writes the answer (manifest answer
// "plugin", PlatformService.ExecuteStream; CONTRACTS §147). The answerlines
// test plugin serves Chat Completions over an upstream that answers in
// lines of JSON (mock-upstream POST /lines), so every byte the client gets
// and every token billed went through the plugin's process.
//
// Two accounts, the first preferred: a case scripts the first account's
// upstream and tells from the record which account answered.
func TestAC44_PluginWritesTheAnswer(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	m := e.Mock()
	platforms := e.NodePlatforms(admin)
	dp := e.NewDerivedPlugin(admin, TestPluginAnswerLines)
	e.InstallVersion(admin, e.TestPluginPackage(TestPluginAnswerLines, dp.Publisher, slices.Collect(maps.Values(platforms))...), nil)

	tn := e.newTenantShell(admin, e.Name("grp-lines"), 1, "50")
	tn.Model = e.RunModelOf(admin, "gpt", "lines")
	first, second := "lines-a-"+e.Name("k"), "lines-b-"+e.Name("k")
	for i, k := range []string{first, second} {
		tn.addAccount(e, admin, AccountSpec{PluginKey: dp.ID, Type: "lines", APIKey: k, Priority: 20 - 10*i}, k)
	}
	firstID, secondID := tn.Accounts[0].ID, tn.Accounts[1].ID
	chat := func(stream bool) *GatewayResult {
		return e.OpenAI(tn.APIKey, "/v1/chat/completions", ChatBody(tn.Model, "hello lines", stream))
	}
	script := func(t *testing.T, r MockRule) {
		t.Helper()
		r.APIKey = first
		m.SetRule(t, r)
		t.Cleanup(func() { m.ClearRule(t, first) })
	}
	record := func(g *GatewayResult) gjson.Result { return e.UsageByRequest(admin, tn.User.UserID, g.RequestID) }
	// untouched fails when a case that was the plugin's failure, or the
	// client's leaving, left a mark on an account.
	untouched := func(t *testing.T) {
		t.Helper()
		for _, id := range []int64{firstID, secondID} {
			a := admin.OK(t, http.MethodGet, fmt.Sprintf("/accounts/%d", id), nil)
			if a.Get("cooldown_until").String() != "" || a.Get("status").String() != "active" {
				t.Fatalf("account %d was blamed: %s", id, a.Raw)
			}
		}
	}

	t.Run("the answer is the plugin's and billed from it", func(t *testing.T) {
		for _, stream := range []bool{false, true} {
			mark := m.Mark(t)
			g := chat(stream)
			if g.Status != 200 {
				t.Fatalf("stream=%v: HTTP %d %s", stream, g.Status, g.Body)
			}
			text := g.JSON().Get("choices.0.message.content").String()
			for _, ev := range g.Events {
				text += ev.Data.Get("choices.0.delta.content").String()
			}
			if text != "Hello from mock-upstream." {
				t.Fatalf("stream=%v: answer %q", stream, text)
			}
			r := oneMockCall(t, m, mark, first, fmt.Sprintf("lines stream=%v", stream))
			if r.Path != "/lines" {
				t.Fatalf("upstream path %s", r.Path)
			}
			u := record(g)
			if !u.Get("success").Bool() || u.Get("account_id").Int() != firstID || u.Get("billing_status").String() != "billed" ||
				u.Get("input_tokens").Int() != MockInputTokens || u.Get("output_tokens").Int() != MockOutputTokens {
				t.Fatalf("stream=%v: the usage is not the one the plugin wrote: %s", stream, u.Raw)
			}
		}
	})

	t.Run("a failure before the commit point moves to another account", func(t *testing.T) {
		for name, rule := range map[string]MockRule{
			"error status":     {Status: 500},
			"error line first": {Text: "@error-first"},
		} {
			script(t, rule)
			for _, stream := range []bool{false, true} {
				g := chat(stream)
				if g.Status != 200 {
					t.Fatalf("%s stream=%v: HTTP %d %s", name, stream, g.Status, g.Body)
				}
				if u := record(g); !u.Get("success").Bool() || u.Get("account_id").Int() != secondID || u.Get("attempts").Int() != 2 {
					t.Fatalf("%s stream=%v: not served by the second account on the second attempt: %s", name, stream, u.Raw)
				}
			}
		}
	})

	t.Run("a failure after the commit point is an error in the stream", func(t *testing.T) {
		script(t, MockRule{Text: "@error-late"})
		mark := m.Mark(t)
		g, err := GatewayTry(e.BaseURL, "/v1/chat/completions", "", ChatBody(tn.Model, "hello lines", true), map[string]string{"Authorization": "Bearer " + tn.APIKey})
		if err != nil || g.Status != 200 || len(g.Events) < 2 {
			t.Fatalf("HTTP %d, %d events, %v", g.Status, len(g.Events), err)
		}
		if last := g.Events[len(g.Events)-1].Data; last.Get("error.message").String() != "overloaded" {
			t.Fatalf("the stream does not end with the protocol's error: %s", last.Raw)
		}
		if calls := m.Since(t, mark); len(calls) != 1 || calls[0].Key() != first {
			t.Fatalf("a committed answer was retried: %d upstream calls", len(calls))
		}
		if u := record(g); u.Get("success").Bool() || u.Get("attempts").Int() != 1 || u.Get("account_id").Int() != firstID {
			t.Fatalf("record of a stream that ended on an error: %s", u.Raw)
		}
	})

	t.Run("a client that leaves", func(t *testing.T) {
		saved := admin.OK(t, http.MethodGet, "/settings/billing", nil).Get("client_disconnect_policy").String()
		t.Cleanup(func() {
			admin.OK(t, http.MethodPut, "/settings/billing", map[string]any{"client_disconnect_policy": saved})
		})
		// 30 words, 100 ms apart: the answer lasts three seconds.
		script(t, MockRule{ChunkDelayMS: 100, Text: strings.TrimSpace(strings.Repeat("word ", 30))})
		for policy, readOn := range map[string]bool{"continue": true, "precharge": false} {
			admin.OK(t, http.MethodPut, "/settings/billing", map[string]any{"client_disconnect_policy": policy})
			left := time.Now()
			s := openChatStream(t, e.BaseURL, tn.APIKey, tn.Model)
			s.close()
			u := e.UsageByRequest(admin, tn.User.UserID, s.requestID)
			if u.Get("success").Bool() || u.Get("error_type").String() != "client_canceled" {
				t.Fatalf("%s: record does not say the client left: %s", policy, u.Raw)
			}
			switch lasted := time.Since(left); {
			case readOn && (lasted < 2*time.Second || u.Get("output_tokens").Int() != MockOutputTokens || u.Get("anomalies.usage_extract").String() != ""):
				t.Fatalf("continue: the plugin's answer was not read to its end (%v): %s", lasted, u.Raw)
			case !readOn && u.Get("anomalies.usage_extract").String() != "precharge":
				t.Fatalf("precharge: %s", u.Raw)
			}
		}
		untouched(t)
	})

	t.Run("a slow client holds the upstream up", func(t *testing.T) {
		script(t, MockRule{Text: "@flood"})
		flood := func() gjson.Result { return m.c.Do(t, http.MethodGet, "/__lines", nil).JSON() }
		s := openChatStream(t, e.BaseURL, tn.APIKey, tn.Model)
		defer s.close()
		// Nobody reads: what the upstream manages to write is what fits the
		// buffers on the way, and it does not grow.
		time.Sleep(3 * time.Second)
		stalled := flood().Get("written").Int()
		time.Sleep(2 * time.Second)
		if f := flood(); f.Get("finished").Bool() || f.Get("written").Int() != stalled || stalled > MockFloodBytes/2 {
			t.Fatalf("the upstream was read on with nobody reading: %d bytes after 3 s, then %s", stalled, f.Raw)
		}
		// The client reads again: the whole answer comes through.
		n := 0
		for {
			line, err := s.br.ReadString('\n')
			n += len(line)
			if err != nil || strings.HasPrefix(line, "data: [DONE]") {
				break
			}
		}
		if f := flood(); !f.Get("finished").Bool() || n < MockFloodBytes {
			t.Fatalf("the answer did not come through: %d bytes read, upstream %s", n, f.Raw)
		}
	})

	t.Run("the idle limit ends a silent plugin", func(t *testing.T) {
		saved := admin.OK(t, http.MethodGet, "/settings/gateway", nil).Get("plugin_answer_idle_timeout_ms").Int()
		if saved != 0 {
			t.Fatalf("plugin_answer_idle_timeout_ms = %d by default, want no limit", saved)
		}
		admin.OK(t, http.MethodPut, "/settings/gateway", map[string]any{"plugin_answer_idle_timeout_ms": 1000})
		t.Cleanup(func() {
			admin.OK(t, http.MethodPut, "/settings/gateway", map[string]any{"plugin_answer_idle_timeout_ms": 0})
		})

		// Before the commit point it is the plugin's failure: another
		// account answers and the first is not blamed.
		script(t, MockRule{Text: "@hang-first"})
		g := chat(true)
		if u := record(g); g.Status != 200 || u.Get("account_id").Int() != secondID || u.Get("attempts").Int() != 2 {
			t.Fatalf("HTTP %d: %s", g.Status, u.Raw)
		}
		untouched(t)

		// After it the client's stream just ends.
		script(t, MockRule{Text: "@hang-late"})
		started := time.Now()
		g, _ = GatewayTry(e.BaseURL, "/v1/chat/completions", "", ChatBody(tn.Model, "hello lines", true), map[string]string{"Authorization": "Bearer " + tn.APIKey})
		if g == nil || g.Status != 200 || time.Since(started) > 30*time.Second {
			t.Fatalf("the stream of a silent plugin was not ended by the limit (%v): %+v", time.Since(started), g)
		}
		if u := record(g); u.Get("success").Bool() || u.Get("error_type").String() != "plugin_unavailable" ||
			!strings.Contains(u.Get("error_message").String(), "plugin_answer_idle_timeout_ms") {
			t.Fatalf("record: %s", u.Raw)
		}
		untouched(t)
	})

	// Last: it kills the plugin.
	t.Run("a plugin that crashes is not the account", func(t *testing.T) {
		// Killing the plugin takes the containers: skip this case, not
		// the parent test (RequireDocker skips e.T).
		if e.DockerHost == "" {
			t.Skip("E2E_DOCKER_HOST not set: the plugin's process cannot be killed")
		}
		script(t, MockRule{Text: "@hang-late"})
		s := openChatStream(t, e.BaseURL, tn.APIKey, tn.Model)
		defer s.close()
		for n := range len(platforms) {
			e.KillPluginProcesses(n+1, TestPluginAnswerLines)
		}
		// The client's stream ends with the plugin's.
		for {
			if _, err := s.br.ReadString('\n'); err != nil {
				break
			}
		}
		if u := e.UsageByRequest(admin, tn.User.UserID, s.requestID); u.Get("success").Bool() || u.Get("error_type").String() != "plugin_unavailable" {
			t.Fatalf("record: %s", u.Raw)
		}
		untouched(t)
		// The plugin comes back and serves again.
		m.ClearRule(t, first)
		Eventually(t, 60*time.Second, time.Second, "the plugin serves again after its crash", func() bool {
			g, err := GatewayTry(e.BaseURL, "/v1/chat/completions", "", ChatBody(tn.Model, "hello lines", false), map[string]string{"Authorization": "Bearer " + tn.APIKey})
			return err == nil && g.Status == 200
		})
		untouched(t)
	})
}

// chatStream is a streaming Chat Completions request whose first chunk has
// been read.
type chatStream struct {
	requestID string
	br        *bufio.Reader
	close     func()
}

// openChatStream sends a streaming chat request and reads up to its first
// chunk. close hangs up: the connection is the request's own.
func openChatStream(t *testing.T, base, apiKey, model string) *chatStream {
	t.Helper()
	raw, _ := json.Marshal(ChatBody(model, "hello lines", true))
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/chat/completions", bytes.NewReader(raw))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	s := &chatStream{requestID: resp.Header.Get("X-Request-Id"), br: bufio.NewReaderSize(resp.Body, 64<<10),
		close: func() { cancel(); _ = resp.Body.Close() }}
	if resp.StatusCode != 200 || s.requestID == "" {
		s.close()
		t.Fatalf("stream did not start: HTTP %d, request id %q", resp.StatusCode, s.requestID)
	}
	for {
		line, err := s.br.ReadString('\n')
		if err != nil {
			s.close()
			t.Fatalf("stream ended before its first chunk: %v", err)
		}
		if strings.HasPrefix(line, "data:") {
			return s
		}
	}
}
