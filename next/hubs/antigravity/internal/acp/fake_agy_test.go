package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
)

// fakeAgy speaks `agy acp` over stdio. The first "MODE:<name>" in a prompt selects its behavior, and every request is
// recorded in $HOME/calls.jsonl.
const fakeAgy = `#!/usr/bin/env python3
import json, os, sys, threading, time

home = os.environ["HOME"]
log_file = sys.argv[sys.argv.index("--log-file") + 1]
tok_path = os.path.join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
lock = threading.Lock()
cancelled = {}
answers = {}
seq = 0

def flag(name):
    return os.path.exists(os.path.join(os.path.dirname(home), name))

def send(obj):
    with lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()

def update(sid, kind, text):
    send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {"sessionUpdate": kind, "content": {"type": "text", "text": text}}}})

def say(sid, text): update(sid, "agent_message_chunk", text)
def think(sid, text): update(sid, "agent_thought_chunk", text)

def log(line):
    with open(log_file, "a") as f:
        f.write(line + "\n")

def done(mid, reason="end_turn", **usage):
    send({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": reason, "usage": usage}})

def fail(mid, message):
    send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32603, "message": message}})

def rotate(token):
    with open(tok_path, "w") as f:
        json.dump({"token": {"refresh_token": token}, "id_token_email": "Found@Example.com"}, f)

def prompt(mid, sid, text):
    mode = text.split("MODE:", 1)[1].split()[0] if "MODE:" in text else ""
    arg = text.split("MODE:" + mode, 1)[1].strip().split("\n")[0] if mode else ""
    if text.endswith('Reply only "ok" for now.)'):
        think(sid, "considering the first part of this long input")
        while not cancelled[sid].wait(0.01): pass
        cancelled[sid].clear()
        done(mid, "cancelled")
    elif mode == "echo":
        say(sid, arg); done(mid, inputTokens=7, outputTokens=5, cachedReadTokens=2)
    elif mode == "many":
        for i in range(3000): say(sid, "%05d;" % i)
        done(mid)
    elif mode == "bigline":
        say(sid, "x" * (17 << 20)); done(mid)
    elif mode == "closestdout":
        os.close(1); time.sleep(60)
    elif mode == "rotate":
        rotate(arg); say(sid, "rotated"); done(mid)
    elif mode == "rotatefail":
        rotate(arg); fail(mid, "upstream broke")
    elif mode == "rotatehang":
        rotate(arg); say(sid, "started"); time.sleep(60)
    elif mode == "slow":
        say(sid, "begin "); time.sleep(float(arg)); say(sid, "end"); done(mid)
    elif mode == "silent":
        cancelled[sid].wait(60)
    elif mode == "logfail":
        log(arg.replace("$SID", sid)); fail(mid, "turn failed")
    elif mode == "tool":
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {"sessionUpdate": "tool_call", "title": "run_command", "content": []}}})
        cancelled[sid].wait(60)
    elif mode == "stringid":
        answers["perm-1"] = threading.Event()
        send({"jsonrpc": "2.0", "id": "perm-1", "method": "session/request_permission", "params": {}})
        say(sid, "answered" if answers["perm-1"].wait(5) else "ignored"); done(mid)
    elif mode == "thinkonly":
        think(sid, "hm")
        done(mid)
    elif mode == "never":
        done(mid)
    elif mode == "unclosed":
        say(sid, 'Sure. <tool_calls>[{"name":"get_weather","argum'); done(mid)
    elif text.startswith("Your previous turn ended"):
        if not flag("stay_silent"): say(sid, "after the reminder")
        done(mid)
    else:
        say(sid, "OK"); done(mid)

for line in sys.stdin:
    msg = json.loads(line)
    mid, method, params = msg.get("id"), msg.get("method", ""), msg.get("params") or {}
    if not method:
        answers[mid].set()
        continue
    with open(os.path.join(home, "calls.jsonl"), "a") as f:
        f.write(json.dumps({"pid": os.getpid(), "method": method, "params": params}) + "\n")
    sid = params.get("sessionId", "")
    if method == "initialize":
        if flag("slow_start"): time.sleep(0.3)
        send({"jsonrpc": "2.0", "id": mid, "result": {}})
    elif method == "session/new":
        if flag("slow_session"): time.sleep(0.4)
        seq += 1
        sid = "sess_%d_%04d" % (os.getpid(), seq)
        cancelled[sid] = threading.Event()
        options = [{"value": m} for m in ("gemini-default", "gemini-2.5-flash", "gemini-4-neon-low", "gemini-4-neon-high", "broken-model")]
        send({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": sid, "configOptions": [{"id": "model", "currentValue": "gemini-default", "options": options}]}})
    elif method == "session/set_config_option" and params["value"] == "broken-model":
        fail(mid, "cannot switch")
    elif method == "session/cancel":
        cancelled[sid].set()
    elif method == "session/prompt":
        text = "".join(b.get("text", "") for b in params["prompt"])
        threading.Thread(target=prompt, args=(mid, sid, text), daemon=True).start()
    else:
        send({"jsonrpc": "2.0", "id": mid, "result": {}})
`

type fakePool struct {
	*Pool
	t   *testing.T
	dir string
	bin string
}

func newFakePool(t *testing.T, cfg PoolConfig) *fakePool {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "agy")
	agytest.WriteExecutable(t, bin, fakeAgy)
	cfg.StateDir, cfg.ReapInterval = dir, time.Hour
	p := NewPool(cfg)
	t.Cleanup(func() { _ = p.Close(context.Background()) })
	return &fakePool{Pool: p, t: t, dir: dir, bin: bin}
}

func (p *fakePool) setFlag(name string) {
	p.t.Helper()
	dir := filepath.Dir(AccountDir(p.dir, 1))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func textRequest(text string) map[string]any {
	return map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": text}}}}}
}

func (p *fakePool) input(text string) TurnInput {
	return TurnInput{AccountID: 1, AgyBin: p.bin, Model: "gemini-2.5-flash", Request: textRequest(text), Tokens: TokenSync{RefreshToken: "rt-1"}}
}

func (p *fakePool) run(in TurnInput) (string, *TurnResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var text strings.Builder
	res, err := p.ExecuteTurn(ctx, in, func(c TurnChunk) error {
		if !c.Thought {
			text.WriteString(c.Text)
		}
		return nil
	})
	return text.String(), res, err
}

type fakeCall struct {
	PID    int            `json:"pid"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

func (p *fakePool) calls(method string) []fakeCall {
	p.t.Helper()
	raw, err := os.ReadFile(filepath.Join(AccountDir(p.dir, 1), "calls.jsonl"))
	if err != nil {
		p.t.Fatal(err)
	}
	var out []fakeCall
	for line := range strings.Lines(string(raw)) {
		var c fakeCall
		if json.Unmarshal([]byte(line), &c) == nil && c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func wantACPError(t *testing.T, err error, status int, code string) *ACPError {
	t.Helper()
	var ae *ACPError
	if !errors.As(err, &ae) || ae.Status != status || ae.ReasonCode != code {
		t.Fatalf("want ACPError %d %q, got %T %v", status, code, err, err)
	}
	return ae
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
