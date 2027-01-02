package acp

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
)

func diskToken(t *testing.T, p *fakePool) string {
	t.Helper()
	raw, err := os.ReadFile(oauthTokenPath(AccountDir(p.dir, 1)))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A request that read the account before it got other credentials and another proxy arrives while a newer one runs.
func TestStaleSnapshotWithOtherProxyDoesNotOverwriteToken(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	fresh := p.input("MODE:slow 1")
	fresh.Tokens.RefreshToken, fresh.CredVersion, fresh.ProxyURL = "rt-NEW", 2, "socks5://127.0.0.1:2"
	type outcome struct {
		res *TurnResult
		err error
	}
	started, done := make(chan struct{}), make(chan outcome, 1)
	var once sync.Once
	go func() {
		res, err := p.ExecuteTurn(context.Background(), fresh, func(TurnChunk) error {
			once.Do(func() { close(started) })
			return nil
		})
		done <- outcome{res, err}
	}()
	<-started

	stale := p.input("MODE:echo hi")
	stale.Tokens.RefreshToken, stale.CredVersion, stale.ProxyURL = "rt-OLD", 1, "socks5://127.0.0.1:1"
	_, _, err := p.run(stale)
	wantACPError(t, err, 503, "")
	_, _, err = p.RunUsageCommand(context.Background(), stale)
	wantACPError(t, err, 503, "")

	if o := <-done; o.err != nil || o.res.RotatedRefresh != "" {
		t.Fatalf("new turn: %+v, %v", o.res, o.err)
	}
	if raw := diskToken(t, p); !strings.Contains(raw, `"rt-NEW"`) {
		t.Fatalf("token file: %s", raw)
	}
	if n := len(p.calls("initialize")); n != 1 {
		t.Fatalf("%d workers started, want 1", n)
	}
}

// Without any worker yet, only the pool's memory of the change can stop the calls from before it.
func TestAdvancedAccountRefusesFormerCalls(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	former := p.input("MODE:echo hi")
	former.CredVersion = 1
	p.AdvanceAccount(1, 2, false)
	_, _, err := p.run(former)
	wantACPError(t, err, 503, "")
	_, _, err = p.RunUsageCommand(context.Background(), former)
	wantACPError(t, err, 503, "")
	if _, err := os.Stat(AccountDir(p.dir, 1)); !os.IsNotExist(err) {
		t.Fatalf("a refused call wrote the account directory: %v", err)
	}
	p.RemoveAccount(1, false) // must not lower the version
	_, _, err = p.run(former)
	wantACPError(t, err, 503, "")
	former.CredVersion = 2
	if _, _, err := p.run(former); err != nil {
		t.Fatal(err)
	}
}

// Calls that wait for a cold start, or perform it, when the account changes must not run on or write anything after it.
func TestAccountAdvancedDuringStart(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	p.setFlag("slow_start")
	in := p.input("MODE:echo hi")
	in.Tokens.RefreshToken, in.CredVersion = "rt-OLD", 1
	errs := make(chan error, 3)
	for range cap(errs) {
		go func() {
			_, _, err := p.run(in)
			errs <- err
		}()
	}
	waitFor(t, "the start", func() bool { _, err := os.Stat(oauthTokenPath(AccountDir(p.dir, 1))); return err == nil })
	p.AdvanceAccount(1, 2, true)
	for range cap(errs) {
		wantACPError(t, <-errs, 503, "")
	}
	in.Tokens.RefreshToken, in.CredVersion = "rt-NEW", 2
	if _, res, err := p.run(in); err != nil || res.RotatedRefresh != "" {
		t.Fatalf("new turn: %+v, %v", res, err)
	}
	if raw := diskToken(t, p); !strings.Contains(raw, `"rt-NEW"`) {
		t.Fatalf("token file: %s", raw)
	}
}

// A running /usage command could still write the former token, so a change ends it first.
func TestAccountChangeEndsRunningUsage(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	agytest.WriteExecutable(t, p.bin, "#!/usr/bin/env python3\nimport os, time\nopen(os.path.join(os.environ['HOME'], 'running'), 'w').close()\ntime.sleep(60)\n")
	in := p.input("")
	in.CredVersion = 1
	done := make(chan error, 1)
	go func() {
		_, _, err := p.RunUsageCommand(context.Background(), in)
		done <- err
	}()
	dir := AccountDir(p.dir, 1)
	waitFor(t, "the command", func() bool { _, err := os.Stat(dir + "/running"); return err == nil })
	p.AdvanceAccount(1, 2, true)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("account directory after the change: %v", err)
	}
	wantACPError(t, <-done, 503, "")
}

func TestRetiredTokenOnDiskIsNoRotation(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	in := p.input("MODE:rotate rt-2")
	if _, res, err := p.run(in); err != nil || res.RotatedRefresh != "rt-2" {
		t.Fatalf("rotation: %+v, %v", res, err)
	}
	if err := writeOAuthTokenDoc(oauthTokenPath(AccountDir(p.dir, 1)), "", "rt-1", "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	in.Request, in.Tokens.RefreshToken = textRequest("MODE:echo hi"), "rt-2"
	if _, res, err := p.run(in); err != nil || res.RotatedRefresh != "" {
		t.Fatalf("the retired token was reported as a rotation: %+v, %v", res, err)
	}
}

// Calls whose access token was refused by the same worker share the one that replaces it.
func TestForceWriteReplacesTheRefusedWorkerOnce(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	in := p.input("MODE:logfail Run: attempt 1 failed: HTTP 401 Unauthenticated")
	in.CredVersion, in.Tokens.AccessToken = 1, "at-1"
	_, _, err := p.run(in)
	refused := wantACPError(t, err, 401, "AUTH_EXPIRED")
	if refused.RefusedWorker == 0 {
		t.Fatal("the refused worker is not named")
	}
	in.Request = textRequest("MODE:echo hi")
	in.Tokens.AccessToken, in.Tokens.ForceWrite, in.RefusedWorker = "", true, refused.RefusedWorker
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, _, err := p.run(in); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(p.calls("initialize")); n != 2 {
		t.Fatalf("%d workers started, want 2", n)
	}
	if raw := diskToken(t, p); !strings.Contains(raw, "2000-01-01") {
		t.Fatalf("the refused access token was not expired: %s", raw)
	}
}

func TestNoOfferedModelsFailsClosed(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	const offer = `"configOptions": [{"id": "model", "currentValue": "gemini-default", "options": options}]`
	script := strings.Replace(fakeAgy, offer, `"configOptions": []`, 1)
	if script == fakeAgy {
		t.Fatal("the fake agy has changed")
	}
	agytest.WriteExecutable(t, p.bin, script)
	in := p.input("MODE:echo hi")
	in.Model = "claude-opus-9"
	_, _, err := p.run(in)
	wantACPError(t, err, 502, "")
	if n := len(p.calls("session/prompt")); n != 0 {
		t.Fatalf("%d prompts reached the default model", n)
	}
	var ae *ACPError
	if errors.As(err, &ae); !strings.Contains(ae.Message, "available models") {
		t.Fatalf("message %q", ae.Message)
	}
}
