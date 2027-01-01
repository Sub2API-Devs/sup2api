package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
)

const (
	zoneProxyA = "http://user1:secret-pw@198.51.100.9:8080"
	zoneProxyB = "http://user2:secret-pw@198.51.100.10:8080"
)

func zoneAnswer(name string) func(http.ResponseWriter, subhubtest.Call) {
	return respond(200, nil, `{"ip":"198.51.100.9","success":true,"timezone":{"id":"`+name+`"}}`)
}

// newZoneEngine returns a started engine without background loops, so that the test runs each pass.
func newZoneEngine(t *testing.T, accounts ...AccountRuntimeInfo) (*Engine, *scriptedBridge, *MemoryAccountBackend, *bytes.Buffer) {
	t.Helper()
	mem := NewMemoryAccountBackend()
	for _, acc := range accounts {
		mem.Put(acc)
	}
	eng, script := startGuardEngine(t, `{"telemetry_enabled":false,"timezone":"Asia/Tokyo"}`, mem)
	log := &bytes.Buffer{}
	eng.log = slog.New(slog.NewTextHandler(log, nil))
	return eng, script, mem, log
}

// zoneOf returns the effective zone of an account and how many calls the passes since the last look made.
func zoneOf(t *testing.T, eng *Engine, script *scriptedBridge, id int64) (string, int) {
	t.Helper()
	acc, err := eng.accounts.GetAccount(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return eng.EffectiveTimezone(acc.TimezoneChoice()).String(), len(script.take())
}

func TestProxyTimezoneFollowsTheProxy(t *testing.T) {
	acc := AccountRuntimeInfo{ID: 1, Timezone: codexprim.TimezoneProxy, ProxyURL: zoneProxyA}
	eng, script, mem, log := newZoneEngine(t, acc)
	step := func(name string, answer func(http.ResponseWriter, subhubtest.Call), want string, wantCalls int) {
		t.Helper()
		script.answer = answer
		eng.RunProxyTimezonePass(context.Background())
		if got, calls := zoneOf(t, eng, script, 1); got != want || calls != wantCalls {
			t.Fatalf("%s: zone %s after %d calls, want %s after %d", name, got, calls, want, wantCalls)
		}
	}
	change := func(proxyURL string) {
		t.Helper()
		cur, _ := mem.GetAccount(context.Background(), 1)
		cur.ProxyURL = proxyURL
		mem.Put(*cur)
	}
	failed := respond(503, nil, `{}`)

	step("not found", failed, "Etc/UTC", 1)
	step("still not found", failed, "Etc/UTC", 1)
	step("found", zoneAnswer("America/New_York"), "America/New_York", 1)
	step("found before", failed, "America/New_York", 0)

	change(zoneProxyB)
	if got, _ := zoneOf(t, eng, script, 1); got != "America/New_York" {
		t.Fatalf("before the lookup of the new proxy: %s", got)
	}
	step("new proxy", zoneAnswer("UTC"), "Etc/UTC", 1)
	step("new proxy again", failed, "Etc/UTC", 0)

	change(zoneProxyA)
	step("another proxy, not found", failed, "Etc/UTC", 1)
	if cur, _ := mem.GetAccount(context.Background(), 1); cur.ProxyTimezone != "" || cur.ProxyTimezoneFP != codexprim.ProxyFingerprint(zoneProxyA) {
		t.Fatalf("stored %q %q", cur.ProxyTimezone, cur.ProxyTimezoneFP)
	}
	step("found later", zoneAnswer("Asia/Shanghai"), "Asia/Shanghai", 1)

	change("")
	step("proxy removed", zoneAnswer("Asia/Shanghai"), "Etc/UTC", 0)

	change(zoneProxyB)
	step("transport error", func(w http.ResponseWriter, _ subhubtest.Call) {
		subhubtest.WriteError(w, http.StatusBadGateway, "connect failed via "+zoneProxyB+" user2:secret-pw@198.51.100.10")
	}, "Etc/UTC", 1)
	if text := log.String(); !strings.Contains(text, "connect failed") || strings.Contains(text, "secret-pw") || strings.Contains(text, "user2") {
		t.Fatalf("log = %s", text)
	}
}

func TestProxyTimezoneLookupRequest(t *testing.T) {
	eng, script, _, _ := newZoneEngine(t, AccountRuntimeInfo{
		ID: 1, Timezone: codexprim.TimezoneProxy, ProxyURL: zoneProxyA, ChatGPTAccountID: "org-1", Credentials: AccountCredentials{AccessToken: "at-1"},
	})
	script.answer = zoneAnswer("Asia/Shanghai")
	eng.RunProxyTimezonePass(context.Background())
	calls := script.take()
	if len(calls) != 1 {
		t.Fatalf("%d calls", len(calls))
	}
	call := calls[0]
	if call.Method != http.MethodGet || call.URL != "https://ipwho.is/?fields=success,ip,timezone.id" || call.Proxy != zoneProxyA || !call.Ephemeral || call.FollowRedirects {
		t.Errorf("call = %+v", call)
	}
	if len(call.Headers) != 1 || call.Header("accept") == "" {
		t.Errorf("headers = %v", call.Headers)
	}
}

func TestProxyTimezoneAsksOnlyForAccountsThatNeedIt(t *testing.T) {
	eng, script, _, _ := newZoneEngine(t,
		AccountRuntimeInfo{ID: 1, Timezone: codexprim.TimezoneProxy},
		AccountRuntimeInfo{ID: 2, Timezone: codexprim.TimezoneProxy, ProxyURL: "  "},
		AccountRuntimeInfo{ID: 3, Timezone: codexprim.TimezoneGlobal, ProxyURL: zoneProxyA},
		AccountRuntimeInfo{ID: 4, Timezone: "Etc/UTC", ProxyURL: zoneProxyA},
	)
	script.answer = zoneAnswer("Asia/Shanghai")
	eng.RunProxyTimezonePass(context.Background())
	for id, want := range map[int64]string{1: "Etc/UTC", 2: "Etc/UTC", 3: "Asia/Tokyo", 4: "Etc/UTC"} {
		if got, calls := zoneOf(t, eng, script, id); got != want || calls != 0 {
			t.Errorf("account %d: %s after %d calls, want %s", id, got, calls, want)
		}
	}
}

func TestProxyTimezoneRefusesUnusableAnswers(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter, subhubtest.Call){
		"no success": respond(200, nil, `{"success":false,"timezone":{"id":"Asia/Shanghai"}}`),
		"status":     respond(429, nil, `{"success":true,"timezone":{"id":"Asia/Shanghai"}}`),
		"redirect":   respond(302, http.Header{"Location": {"http://portal.example/"}}, ``),
		"no zone":    respond(200, nil, `{"success":true}`),
		"Local":      zoneAnswer("Local"),
		"offset":     zoneAnswer("UTC+8"),
		"no json":    respond(200, nil, `<html></html>`),
		"too long":   respond(200, nil, `{"success":true,"timezone":{"id":"Asia/Shanghai"},"x":"`+strings.Repeat("x", maxProxyTimezoneBody)+`"}`),
	} {
		eng, script, _, _ := newZoneEngine(t)
		script.answer = answer
		if zone, err := eng.lookupProxyTimezone(context.Background(), zoneProxyA); err == nil {
			t.Errorf("%s: %s", name, zone)
		}
	}
}

// The loop runs at the start and after an account changed, and Shutdown ends a lookup that hangs without storing it.
func TestProxyTimezoneLoop(t *testing.T) {
	mem := NewMemoryAccountBackend()
	mem.Put(AccountRuntimeInfo{ID: 1, Timezone: codexprim.TimezoneProxy, ProxyURL: zoneProxyA})
	br, script := newScriptedBridge(t, zoneAnswer("Asia/Shanghai"))
	eng, err := New(Config{
		Endpoints: Endpoints{Auth: "https://auth.openai.com", ChatGPT: "https://chatgpt.com"}, Bridge: br, Accounts: mem,
		InitialSettings: []byte(`{"telemetry_enabled":false}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	wait := func(what string, done func(AccountRuntimeInfo) bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			acc, err := mem.GetAccount(context.Background(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if done(*acc) {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: %+v", what, acc)
			}
		}
	}
	wait("at the start", func(a AccountRuntimeInfo) bool { return a.ProxyTimezone == "Asia/Shanghai" })

	acc, _ := mem.GetAccount(context.Background(), 1)
	acc.ProxyURL = zoneProxyB
	mem.Put(*acc)
	eng.OnAccountPolicyUpdated(context.Background(), 1)
	wait("after a change", func(a AccountRuntimeInfo) bool {
		return a.ProxyTimezoneFP == codexprim.ProxyFingerprint(zoneProxyB)
	})

	asked := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	script.mu.Lock()
	script.answer = func(http.ResponseWriter, subhubtest.Call) {
		close(asked)
		<-release
	}
	script.mu.Unlock()
	acc.ProxyURL = zoneProxyA
	acc.ProxyTimezone, acc.ProxyTimezoneFP = "Asia/Shanghai", "other"
	mem.Put(*acc)
	eng.OnAccountUpdated(context.Background(), 1)
	<-asked
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := eng.Shutdown(ctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got, _ := mem.GetAccount(context.Background(), 1); got.ProxyTimezone != "Asia/Shanghai" || got.ProxyTimezoneFP != "other" {
		t.Errorf("an interrupted lookup stored %q %q", got.ProxyTimezone, got.ProxyTimezoneFP)
	}
}
