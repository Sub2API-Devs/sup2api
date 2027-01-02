package acp_test

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
)

func encodeVarint(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v == 0 {
			out = append(out, b)
			return out
		}
		out = append(out, b|0x80)
	}
}

func encodeBytesField(fieldNum uint64, val []byte) []byte {
	tag := encodeVarint((fieldNum << 3) | 2)
	ln := encodeVarint(uint64(len(val)))
	out := make([]byte, 0, len(tag)+len(ln)+len(val))
	out = append(out, tag...)
	out = append(out, ln...)
	out = append(out, val...)
	return out
}

func buildTestStepPayload(rawSig []byte, respID string) []byte {
	var inner []byte
	inner = append(inner, encodeBytesField(6, []byte(respID))...)
	inner = append(inner, encodeBytesField(14, rawSig)...)
	return encodeBytesField(20, inner)
}

func TestExtractThoughtSignatureFromStepPayload(t *testing.T) {
	rawSig := []byte("0123456789abcdef-google-tink-sig")
	payload := buildTestStepPayload(rawSig, "resp_abc123456789")
	gotSig, gotID := acp.ExtractThoughtSignatureFromStepPayload(payload)
	wantSig := base64.StdEncoding.EncodeToString(rawSig)
	if gotSig != wantSig || gotID != "resp_abc123456789" {
		t.Fatalf("got sig=%q id=%q, want sig=%q id=%q", gotSig, gotID, wantSig, "resp_abc123456789")
	}
}

func writeFakeAgyScript(t *testing.T, dir string, stepPayloadHex string) string {
	t.Helper()
	bin := filepath.Join(dir, "fake-agy")
	script := `#!/usr/bin/env python3
import json, os, sys

log_file = ""
for i, a in enumerate(sys.argv):
    if a == "--log-file" and i + 1 < len(sys.argv):
        log_file = sys.argv[i + 1]

home = os.environ.get("HOME", "")
env_dump = os.path.join(home, "seen_env.json")
with open(env_dump, "w") as f:
    json.dump({
        "HOME": home,
        "TZ": os.environ.get("TZ", ""),
        "HTTPS_PROXY": os.environ.get("HTTPS_PROXY", ""),
        "AGY_CLI_DISABLE_AUTO_UPDATE": os.environ.get("AGY_CLI_DISABLE_AUTO_UPDATE", ""),
        "AGY_CLI_AUTO_COMPACT_OVERRIDE": os.environ.get("AGY_CLI_AUTO_COMPACT_OVERRIDE", ""),
    }, f)

sid = "sess_fake_12345678"

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method", "")
    if method == "initialize":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1}}) + "\n")
        sys.stdout.flush()
    elif method == "session/new":
        sys.stdout.write(json.dumps({
            "jsonrpc": "2.0",
            "id": mid,
            "result": {
                "sessionId": sid,
                "configOptions": [{"id": "model", "currentValue": "gemini-2.5-flash", "options": [{"value": "gemini-2.5-flash"}]}]
            }
        }) + "\n")
        sys.stdout.flush()
    elif method == "session/set_config_option":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {}}) + "\n")
        sys.stdout.flush()
    elif method == "session/prompt":
        params = msg.get("params", {})
        blocks = params.get("prompt", [])
        full_text = "\n".join(b.get("text", "") for b in blocks if b.get("type") == "text")
        # Test reverse permission request handling -> expect cancelled response
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": 9001, "method": "session/request_permission", "params": {}}) + "\n")
        sys.stdout.flush()
        perm_line = sys.stdin.readline().strip()
        perm_resp = json.loads(perm_line)
        assert perm_resp["result"]["outcome"]["outcome"] == "cancelled"

        if "TRIGGER_VERIFY_SOFT" in full_text:
            if log_file:
                with open(log_file, "a") as lf:
                    lf.write('403 "reason": "VALIDATION_REQUIRED" https://accounts.google.com/v3/signin/continue?flow=abc\n')
            sys.stdout.write(json.dumps({
                "jsonrpc": "2.0",
                "method": "session/update",
                "params": {"sessionId": sid, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "⚠ Verification Required"}}}
            }) + "\n")
            sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn"}}) + "\n")
            sys.stdout.flush()
            continue

        # Write fake conversation SQLite payload for thoughtSignature extraction
        conv_dir = os.path.join(home, ".gemini", "antigravity-cli", "conversations")
        os.makedirs(conv_dir, exist_ok=True)
        with open(os.path.join(conv_dir, sid + ".db"), "wb") as df:
            df.write(bytes.fromhex("` + stepPayloadHex + `"))

        for kind, chunk in [
            ("agent_thought_chunk", "thinking step..."),
            ("agent_message_chunk", "Hello world! "),
            ("agent_message_chunk", '<tool_calls>[{"name":"read_file","arguments":{"path":"README.md"}}]</tool_calls>'),
        ]:
            sys.stdout.write(json.dumps({
                "jsonrpc": "2.0",
                "method": "session/update",
                "params": {"sessionId": sid, "update": {"sessionUpdate": kind, "content": {"type": "text", "text": chunk}}}
            }) + "\n")
            sys.stdout.flush()

        sys.stdout.write(json.dumps({
            "jsonrpc": "2.0",
            "id": mid,
            "result": {"stopReason": "end_turn", "usage": {"inputTokens": 25, "outputTokens": 18, "thoughtTokens": 6}}
        }) + "\n")
        sys.stdout.flush()
    elif method == "session/close":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {}}) + "\n")
        sys.stdout.flush()
`
	agytest.WriteExecutable(t, bin, script)
	return bin
}

func encodeHex(b []byte) string {
	const hextable = "0123456789abcdef"
	dst := make([]byte, len(b)*2)
	for i, v := range b {
		dst[i*2] = hextable[v>>4]
		dst[i*2+1] = hextable[v&0x0f]
	}
	return string(dst)
}

func TestACPPoolStreamingToolBridgeAndEviction(t *testing.T) {
	tmp := t.TempDir()
	rawSig := []byte("acp-step-payload-tink-signature-bytes!")
	stepHex := encodeHex(buildTestStepPayload(rawSig, "resp_acp_987654321"))
	fakeBin := writeFakeAgyScript(t, tmp, stepHex)

	pool := acp.NewPool(acp.PoolConfig{
		StateDir:     tmp,
		IdleTimeout:  time.Minute,
		MaxActive:    1,
		RecycleTurns: 50,
		ReapInterval: time.Hour,
	})
	defer func() { _ = pool.Close(context.Background()) }()

	var chunks []acp.TurnChunk
	res, err := pool.ExecuteTurn(context.Background(), acp.TurnInput{
		AccountID: 1,
		AgyBin:    fakeBin,
		ProxyURL:  "socks5://u:p@198.51.100.10:1080",
		Timezone:  "America/Los_Angeles",
		Model:     "gemini-2.5-flash",
		Tokens:    acp.TokenSync{RefreshToken: "test_rt_synth_acp_1"},
		Request: map[string]any{
			"contents": []any{
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Read README"}}},
			},
			"tools": []any{
				map[string]any{"functionDeclarations": []any{
					map[string]any{"name": "read_file", "description": "Read a file"},
				}},
			},
		},
	}, func(c acp.TurnChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	if err != nil {
		t.Fatalf("ExecuteTurn failed: %v", err)
	}
	if res.ResponseID != "resp_acp_987654321" || res.ThoughtSignature != base64.StdEncoding.EncodeToString(rawSig) {
		t.Fatalf("unexpected TurnResult: %+v", res)
	}

	var sawThought, sawText, sawTool bool
	for _, c := range chunks {
		if c.Thought && c.Text == "thinking step..." {
			sawThought = true
		}
		if !c.Thought && strings.Contains(c.Text, "Hello world!") {
			sawText = true
		}
		if strings.Contains(c.Text, "<tool_calls>") {
			t.Fatalf("raw <tool_calls> leaked into text chunk: %q", c.Text)
		}
		if len(c.ToolCalls) == 1 && c.ToolCalls[0].Name == "read_file" {
			sawTool = true
		}
	}
	if !sawThought || !sawText || !sawTool {
		t.Fatalf("missing stream items: thought=%v text=%v tool=%v chunks=%+v", sawThought, sawText, sawTool, chunks)
	}

	// Verify 0700 directory permission and the env vars: the proxy as configured, and TZ.
	accDir := acp.AccountDir(tmp, 1)
	st, err := os.Stat(accDir)
	if err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o700) {
		t.Fatalf("account dir mode = %o, want 0700", st.Mode().Perm())
	}
	seenEnv, err := os.ReadFile(filepath.Join(accDir, "seen_env.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(seenEnv), "socks5://u:p@198.51.100.10:1080") || strings.Contains(string(seenEnv), "socks5h://") || !strings.Contains(string(seenEnv), "America/Los_Angeles") {
		t.Fatalf("unexpected subprocess env: %s", string(seenEnv))
	}

	// Verify soft-error + acp.log verify_url detection AND MaxActive=1 LRU eviction of account #1's idle worker.
	_, err = pool.ExecuteTurn(context.Background(), acp.TurnInput{
		AccountID: 2,
		AgyBin:    fakeBin,
		Model:     "gemini-2.5-flash",
		Tokens:    acp.TokenSync{RefreshToken: "test_rt_synth_acp_2"},
		Request: map[string]any{
			"contents": []any{
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": "TRIGGER_VERIFY_SOFT"}}},
			},
		},
	}, nil)
	acpErr, ok := err.(*acp.ACPError)
	if !ok || acpErr.Status != 403 || acpErr.ReasonCode != "VALIDATION_REQUIRED" || !strings.HasPrefix(acpErr.VerifyURL, "https://accounts.google.com/") {
		t.Fatalf("expected 403 VALIDATION_REQUIRED with verify_url, got %T %+v", err, err)
	}
	if pool.HasActiveWorker(1) {
		t.Fatal("expected account 1 idle worker to be LRU-evicted when account 2 started with MaxActive=1")
	}

	// Verify idle timeout reaping.
	reaped := pool.EvictIdle(10*time.Millisecond, time.Now().Add(time.Second))
	if reaped != 1 || pool.ActiveSessionsCount() != 0 {
		t.Fatalf("expected 1 worker reaped and 0 active sessions, got reaped=%d active=%d", reaped, pool.ActiveSessionsCount())
	}
}
