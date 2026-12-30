package acp_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
)

func TestTokenSyncPGAuthorityAndNoFalseRotation(t *testing.T) {
	tmp := t.TempDir()
	// 1. Pre-seed stale refresh_token on disk before PrepareAccountHome runs with fresh PG token.
	home1, err := acp.PrepareAccountHome(tmp, 10, acp.TokenSync{
		AccessToken:  "at_old",
		RefreshToken: "1//0gStaleRevokedTokenOnDisk",
	})
	if err != nil {
		t.Fatalf("initial PrepareAccountHome: %v", err)
	}
	if home1.RotatedRefresh != "" || home1.BaselineRefresh != "1//0gStaleRevokedTokenOnDisk" {
		t.Fatalf("unexpected initial home token state: %+v", home1)
	}

	// 2. Simulate PG credential update (new refresh_token in PG, ForceWrite=false).
	// PrepareAccountHome MUST overwrite disk with PG's fresh token and NEVER report the stale file token as rotated!
	home2, err := acp.PrepareAccountHome(tmp, 10, acp.TokenSync{
		AccessToken:  "at_fresh",
		RefreshToken: "1//0gFreshReauthorizedTokenFromPG",
	})
	if err != nil {
		t.Fatalf("reauth PrepareAccountHome: %v", err)
	}
	if home2.RotatedRefresh != "" {
		t.Fatalf("stale disk token must never be reported as RotatedRefresh: got %q", home2.RotatedRefresh)
	}
	tokPath := filepath.Join(home2.HomeDir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	rawDisk, err := os.ReadFile(tokPath)
	if err != nil {
		t.Fatalf("read synced token file: %v", err)
	}
	if !strings.Contains(string(rawDisk), "1//0gFreshReauthorizedTokenFromPG") || strings.Contains(string(rawDisk), "1//0gStaleRevokedTokenOnDisk") {
		t.Fatalf("expected PG fresh token written to disk, got: %s", string(rawDisk))
	}

	// 3. When subprocess does NOT rotate the token, ReadRotatedRefreshToken returns "".
	if got := acp.ReadRotatedRefreshToken(home2.HomeDir, home2.BaselineRefresh); got != "" {
		t.Fatalf("expected empty RotatedRefresh when file unchanged, got %q", got)
	}

	// 4. When subprocess genuinely rotates refresh_token on disk, ReadRotatedRefreshToken detects it.
	rotatedJSON := `{"token":{"access_token":"at_2","token_type":"Bearer","refresh_token":"1//0gGenuinelyRotatedByAgyCLI","expiry":"2027-01-01T00:00:00Z"},"auth_method":"consumer"}`
	if err := os.WriteFile(tokPath, []byte(rotatedJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := acp.ReadRotatedRefreshToken(home2.HomeDir, home2.BaselineRefresh); got != "1//0gGenuinelyRotatedByAgyCLI" {
		t.Fatalf("expected rotated token detected, got %q", got)
	}
}

func writeConcurrentAndLogFakeAgy(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "fake-agy-concurrent")
	script := `#!/usr/bin/env python3
import json, os, sys, threading, time

log_file = ""
for i, a in enumerate(sys.argv):
    if a == "--log-file" and i + 1 < len(sys.argv):
        log_file = sys.argv[i + 1]

home = os.environ.get("HOME", "")
out_lock = threading.Lock()
seq = 0
cancelled = set()

def send(obj):
    with out_lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()

def handle_prompt(mid, sid, text):
    if "GENERIC_RPC_ERR" in text:
        send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32603, "message": "upstream transient internal failure"}})
        return
    if "CONCURRENT_FAIL_LOG" in text:
        time.sleep(0.08)
        if log_file:
            with open(log_file, "a") as lf:
                lf.write('Run: attempt 1 failed: HTTP 403 "VALIDATION_REQUIRED" https://accounts.google.com/v3/signin/continue?flow=badB\n')
        send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32001, "message": "turn B failed"}})
        return
    if "CONCURRENT_SLOW_THOUGHT" in text:
        send({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {"sessionId": sid, "update": {"sessionUpdate": "agent_thought_chunk", "content": {"type": "text", "text": "deep thinking A..."}}}
        })
        time.sleep(0.55)
        if sid in cancelled:
            send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32800, "message": "healthy turn A was mistakenly cancelled"}})
            return
        send({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {"sessionId": sid, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "Healthy answer A"}}}
        })
        send({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn", "usage": {"inputTokens": 10, "outputTokens": 6, "thoughtTokens": 3}}})
        return
    conv_dir = os.path.join(home, ".gemini", "antigravity-cli", "conversations")
    os.makedirs(conv_dir, exist_ok=True)
    with open(os.path.join(conv_dir, sid + ".db"), "wb") as df:
        df.write(b"temp-sqlite-bytes")
    send({
        "jsonrpc": "2.0",
        "method": "session/update",
        "params": {"sessionId": sid, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "OK"}}}
    })
    send({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn", "usage": {"inputTokens": 4, "outputTokens": 2}}})

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method", "")
    params = msg.get("params") or {}
    if method == "initialize":
        send({"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1}})
    elif method == "session/new":
        seq += 1
        sid = f"sess_conc_{seq:04d}_abcd"
        send({
            "jsonrpc": "2.0",
            "id": mid,
            "result": {"sessionId": sid, "configOptions": [{"id": "model", "currentValue": "gemini-2.5-flash", "options": [{"value": "gemini-2.5-flash"}]}]}
        })
    elif method in ("session/set_config_option", "session/close"):
        send({"jsonrpc": "2.0", "id": mid, "result": {}})
    elif method == "session/cancel":
        cancelled.add(params.get("sessionId", ""))
    elif method == "session/prompt":
        sid = params.get("sessionId", "")
        blocks = params.get("prompt") or []
        txt = "\n".join(b.get("text", "") for b in blocks if b.get("type") == "text")
        threading.Thread(target=handle_prompt, args=(mid, sid, txt), daemon=True).start()
`
	agytest.WriteExecutable(t, bin, script)
	return bin
}

func TestStaleLogOffsetIsolationConcurrentTurnSafetyAndConversationCleanup(t *testing.T) {
	tmp := t.TempDir()
	fakeBin := writeConcurrentAndLogFakeAgy(t, tmp)

	pool := acp.NewPool(acp.PoolConfig{
		StateDir:     tmp,
		IdleTimeout:  time.Minute,
		RecycleTurns: 100,
		ReapInterval: time.Hour,
	})
	defer func() { _ = pool.Close(context.Background()) }()

	// Pre-seed historical VALIDATION_REQUIRED line in gw/acp.log BEFORE worker starts.
	accDir := acp.AccountDir(tmp, 7)
	if err := os.MkdirAll(filepath.Join(accDir, "gw"), 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(accDir, "gw", "acp.log")
	staleLine := "Run: attempt 1 failed: HTTP 403 \"VALIDATION_REQUIRED\" https://accounts.google.com/v3/signin/continue?flow=old_stale\n"
	if err := os.WriteFile(logPath, []byte(staleLine), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Warm up worker and verify temporary conversations/<sid>.db is cleaned up after session/close ([IS-5]).
	res, err := pool.ExecuteTurn(context.Background(), acp.TurnInput{
		AccountID: 7,
		AgyBin:    fakeBin,
		Model:     "gemini-2.5-flash",
		Tokens:    acp.TokenSync{RefreshToken: "1//0gTestAccountSevenToken"},
		Request: map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Hello"}}}},
		},
	}, nil)
	if err != nil {
		t.Fatalf("warm-up ExecuteTurn failed: %v", err)
	}
	if res.RotatedRefresh != "" {
		t.Fatalf("expected no false RotatedRefresh on normal turn, got %q", res.RotatedRefresh)
	}
	convDir := filepath.Join(accDir, ".gemini", "antigravity-cli", "conversations")
	entries, _ := os.ReadDir(convDir)
	if len(entries) != 0 {
		t.Fatalf("expected temporary session .db cleaned up after turn, remaining=%d", len(entries))
	}

	// 2. Append a historical VALIDATION_REQUIRED line while worker is already alive,
	// then run a new turn that hits a plain generic RPC error -> MUST NOT resurrect 403 VALIDATION_REQUIRED ([MF-4] #1)!
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(staleLine)
	_ = f.Close()

	_, err = pool.ExecuteTurn(context.Background(), acp.TurnInput{
		AccountID: 7,
		AgyBin:    fakeBin,
		Model:     "gemini-2.5-flash",
		Tokens:    acp.TokenSync{RefreshToken: "1//0gTestAccountSevenToken"},
		Request: map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "GENERIC_RPC_ERR"}}}},
		},
	}, nil)
	acpErr, ok := err.(*acp.ACPError)
	if !ok || acpErr.Status != 502 || acpErr.ReasonCode == "VALIDATION_REQUIRED" {
		t.Fatalf("stale VALIDATION_REQUIRED log resurrected on generic RPC error: got %T %+v", err, err)
	}

	// 3. Concurrent turns A & B on the same worker ([MF-4] #2):
	// Turn A emits thought chunks and takes 550ms; Turn B writes VALIDATION_REQUIRED into shared acp.log and fails.
	// Turn A MUST complete cleanly without being aborted by Turn B's log delta!
	var wg sync.WaitGroup
	var errA, errB error
	var textA strings.Builder

	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errA = pool.ExecuteTurn(context.Background(), acp.TurnInput{
			AccountID: 7,
			AgyBin:    fakeBin,
			Model:     "gemini-2.5-flash",
			Tokens:    acp.TokenSync{RefreshToken: "1//0gTestAccountSevenToken"},
			Request: map[string]any{
				"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "CONCURRENT_SLOW_THOUGHT"}}}},
			},
		}, func(c acp.TurnChunk) error {
			textA.WriteString(c.Text)
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		time.Sleep(40 * time.Millisecond)
		_, errB = pool.ExecuteTurn(context.Background(), acp.TurnInput{
			AccountID: 7,
			AgyBin:    fakeBin,
			Model:     "gemini-2.5-flash",
			Tokens:    acp.TokenSync{RefreshToken: "1//0gTestAccountSevenToken"},
			Request: map[string]any{
				"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "CONCURRENT_FAIL_LOG"}}}},
			},
		}, nil)
	}()
	wg.Wait()

	if errB == nil {
		t.Fatal("expected concurrent turn B to fail")
	}
	if errA != nil {
		t.Fatalf("healthy concurrent turn A was killed by turn B's shared log error: %v", errA)
	}
	if !strings.Contains(textA.String(), "deep thinking A...") || !strings.Contains(textA.String(), "Healthy answer A") {
		t.Fatalf("unexpected healthy turn A stream content: %q", textA.String())
	}

	// 4. PruneStateDirs ages out >2h conversations/*.db and truncates oversized idle gw/acp.log ([IS-5]).
	if err := os.MkdirAll(convDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldDB := filepath.Join(convDir, "stale_old.db")
	freshDB := filepath.Join(convDir, "fresh_keep.db")
	_ = os.WriteFile(oldDB, []byte("old"), 0o600)
	_ = os.WriteFile(freshDB, []byte("fresh"), 0o600)
	oldTime := time.Now().Add(-3 * time.Hour)
	_ = os.Chtimes(oldDB, oldTime, oldTime)
	_ = os.WriteFile(logPath, []byte(strings.Repeat("L", 2048)), 0o600)

	pool.PruneStateDirs(time.Now(), 2*time.Hour, 512)

	if _, sErr := os.Stat(oldDB); !os.IsNotExist(sErr) {
		t.Fatalf("expected >2h conversation db removed, stat err=%v", sErr)
	}
	if _, sErr := os.Stat(freshDB); sErr != nil {
		t.Fatalf("expected fresh conversation db kept, stat err=%v", sErr)
	}
	if sz := acp.CurrentLogSize(accDir); sz != 0 {
		t.Fatalf("expected oversized idle gw/acp.log truncated to 0, got %d bytes", sz)
	}
}
