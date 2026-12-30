package engine

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// recordingBackend records the writes that follow a turn. Any call it does not expect panics.
type recordingBackend struct {
	AccountBackend
	rotated []string // "baseline>new email"
	bans    []string // "code url"
}

func (b *recordingBackend) SaveAccountState(_ context.Context, _ int64, used string, up AccountStateUpdate) error {
	b.rotated = append(b.rotated, strings.TrimSpace(used+">"+up.RefreshToken+" "+up.Email))
	return nil
}

func (b *recordingBackend) RecordAccountBanned(_ context.Context, _ int64, banCode, appealURL, _, _ string, _ bool) error {
	b.bans = append(b.bans, banCode+" "+appealURL)
	return nil
}

func (*recordingBackend) RecordCallOutcome(context.Context, int64, int, string, bool) error {
	return nil
}
func (*recordingBackend) RecordDataPlaneSuccess(context.Context, int64) error { return nil }

// rotatingAgy records its starts in $HOME/starts. On the prompt "rotate" it writes rt-1 to its token file and answers;
// on "hang" it writes rt-2 and never answers.
const rotatingAgy = `#!/usr/bin/env python3
import json, os, sys
home = os.environ["HOME"]
with open(os.path.join(home, "starts"), "a") as f: f.write("x")
def send(m): print(json.dumps(dict(m, jsonrpc="2.0")), flush=True)
def rotate(rt):
    with open(os.path.join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"), "w") as f:
        json.dump({"token": {"refresh_token": rt}}, f)
def say(text): send({"method": "session/update", "params": {"sessionId": "s1", "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": text}}}})
for line in sys.stdin:
    m = json.loads(line)
    mid, method = m.get("id"), m.get("method", "")
    if method == "session/prompt":
        text = json.dumps(m["params"]["prompt"])
        if "hang" in text:
            rotate("rt-2")
            say("started")
            continue
        if "rotate" in text: rotate("rt-1")
        say("done")
        send({"id": mid, "result": {"stopReason": "end_turn"}})
    elif method == "session/new": send({"id": mid, "result": {"sessionId": "s1", "configOptions": [{"id": "model", "currentValue": "gemini-2.5-flash", "options": [{"value": "gemini-2.5-flash"}]}]}})
    elif mid is not None: send({"id": mid, "result": {}})
`

func newACPTestEngine(t *testing.T) (*Engine, *recordingBackend, string) {
	t.Helper()
	stateDir, bin := t.TempDir(), filepath.Join(t.TempDir(), "agy")
	agytest.WriteExecutable(t, bin, rotatingAgy)
	backend := &recordingBackend{}
	e, err := New(Config{
		ACP:      acp.NewPool(acp.PoolConfig{StateDir: stateDir}),
		Accounts: backend, CLIBin: bin, StateDir: stateDir, LazyQuotaDelay: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })
	return e, backend, filepath.Join(acp.AccountDir(stateDir, 1), "starts")
}

func runTestTurn(ctx context.Context, e *Engine, acc AccountRecord, text string, emit func([]any) error) error {
	request := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": text}}}}}
	_, err := e.runACPTurn(ctx, &GenerateInput{Account: acc, Model: "gemini-2.5-flash"}, request, e.Settings(), emit)
	return err
}

func ignoreParts([]any) error { return nil }

func TestACPTurnCarriesProxyPolicyAndGeneration(t *testing.T) {
	e, backend, starts := newACPTestEngine(t)
	acc := AccountRecord{ID: 1, Tokens: AccountTokens{AccessToken: "at", RefreshToken: "rt-0", ExpiresAt: time.Now().Add(time.Hour)}}

	if err := e.UpdateSettings([]byte(`{"require_proxy":true}`)); err != nil {
		t.Fatal(err)
	}
	var he *hubcore.HubError
	if err := runTestTurn(context.Background(), e, acc, "hi", ignoreParts); !errors.As(err, &he) || he.Code != hubcore.CodeProxyError {
		t.Fatalf("turn without the required proxy: %v", err)
	}
	if _, err := os.Stat(starts); !os.IsNotExist(err) {
		t.Fatalf("agy was started: %v", err)
	}

	if err := e.UpdateSettings([]byte(`{"require_proxy":false}`)); err != nil {
		t.Fatal(err)
	}
	e.OnAccountCredentialsUpdated(acc.ID)
	acc.Generation = e.Generation(acc.ID)
	if err := runTestTurn(context.Background(), e, acc, "rotate", ignoreParts); err != nil {
		t.Fatal(err)
	}
	if len(backend.rotated) != 1 || backend.rotated[0] != "rt-0>rt-1" {
		t.Fatalf("rotations stored: %q", backend.rotated)
	}
	// Loaded before the present authorization: only its generation tells that the unknown token is no newer one. The
	// pool refuses it even when it got past the engine's own check.
	late := acc
	late.Generation, late.Tokens.RefreshToken = acc.Generation-1, "rt-former"
	if err := runTestTurn(context.Background(), e, late, "hi", ignoreParts); !errors.As(err, &he) || he.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("late turn: %v", err)
	}
	if _, err := e.fetchUsageDoc(context.Background(), &late, e.Settings()); !errors.As(err, &he) || he.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("late usage query: %v", err)
	}
	if raw, err := os.ReadFile(starts); err != nil || string(raw) != "x" {
		t.Fatalf("agy starts %q, %v: the late call restarted the worker with former credentials", raw, err)
	}
}

func TestACPCanceledTurnKeepsRotatedToken(t *testing.T) {
	e, backend, _ := newACPTestEngine(t)
	acc := AccountRecord{ID: 1, Tokens: AccountTokens{AccessToken: "at", RefreshToken: "rt-0", ExpiresAt: time.Now().Add(time.Hour)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := runTestTurn(ctx, e, acc, "hang", func([]any) error { cancel(); return nil })
	var he *hubcore.HubError
	if !errors.As(err, &he) || he.HTTPStatus != 499 {
		t.Fatalf("canceled turn: %v", err)
	}
	if len(backend.rotated) != 1 || backend.rotated[0] != "rt-0>rt-2" {
		t.Fatalf("rotations stored: %q", backend.rotated)
	}
}

func TestACPFailureKeepsRotatedTokenAndAppealURL(t *testing.T) {
	const appeal = "https://forms.gle/OwnAppealForm"
	live := context.Background()
	canceled, cancel := context.WithCancel(live)
	cancel()
	for name, tc := range map[string]struct {
		ctx     context.Context
		err     *acp.ACPError
		status  int
		rotated string
		ban     string
	}{
		"failed":       {ctx: live, err: &acp.ACPError{Status: 502, AccountState: acp.AccountState{RotatedRefresh: "rt-1"}}, status: 502, rotated: "rt-0>rt-1"},
		"canceled":     {ctx: canceled, err: &acp.ACPError{Status: 499, AccountState: acp.AccountState{RotatedRefresh: "rt-1", DiscoveredEmail: "a@example.com"}}, status: 499, rotated: "rt-0>rt-1 a@example.com"},
		"revoked":      {ctx: canceled, err: &acp.ACPError{Status: 401, AccountState: acp.AccountState{RotatedRefresh: "rt-1"}, AuthRevoked: true}, status: 499},
		"terms broken": {ctx: live, err: &acp.ACPError{Status: 403, ReasonCode: "TOS_VIOLATION", AppealURL: appeal}, status: 403, ban: "TOS_VIOLATION " + appeal},
		"disabled":     {ctx: live, err: &acp.ACPError{Status: 403, ReasonCode: "ACCOUNT_DISABLED", AppealURL: appeal}, status: 403, ban: "ACCOUNT_DISABLED " + appeal},
	} {
		t.Run(name, func(t *testing.T) {
			e, backend, _ := newACPTestEngine(t)
			he := e.handleACPFailure(tc.ctx, AccountRecord{ID: 1, Tokens: AccountTokens{RefreshToken: "rt-0"}}, "gemini-2.5-flash", tc.err, true)
			if he.HTTPStatus != tc.status || strings.Join(backend.rotated, ",") != tc.rotated || strings.Join(backend.bans, ",") != tc.ban {
				t.Fatalf("status %d, rotated %q, bans %q", he.HTTPStatus, backend.rotated, backend.bans)
			}
			if tc.ban != "" && (he.Code != hubcore.CodeAccountBanned || he.AppealURL != appeal || tc.status != http.StatusForbidden) {
				t.Fatalf("error of a ban: %+v", he)
			}
		})
	}
}

// Whichever of several changes comes last, the pool follows the settings that are in force.
func TestConcurrentSettingsLeaveThePoolInStep(t *testing.T) {
	e, _, _ := newACPTestEngine(t)
	for round := range 200 {
		var wg sync.WaitGroup
		for _, raw := range []string{`{"require_proxy":true}`, `{"require_proxy":false}`} {
			wg.Go(func() {
				if err := e.UpdateSettings([]byte(raw)); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		_, _, err := e.acpPool.RunUsageCommand(t.Context(), acp.TurnInput{AccountID: 1, AgyBin: "/nonexistent/agy"})
		var ae *acp.ACPError
		refused := errors.As(err, &ae) && ae.ProxyUnreachable
		if want := e.Settings().RequireProxy; refused != want {
			t.Fatalf("round %d: require_proxy is %v, the pool says %v (%v)", round, want, refused, err)
		}
	}
}
