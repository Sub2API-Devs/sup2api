package acp

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func newSmallReader(s string) *bufio.Reader { return bufio.NewReaderSize(strings.NewReader(s), 16) }

func TestRequiredProxy(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	in := p.input("MODE:echo hi")
	in.RequireProxy, in.ProxyURL = true, "  "
	_, _, err := p.run(in)
	ae := wantACPError(t, err, 502, "PROXY_UNREACHABLE")
	if !ae.ProxyUnreachable || ae.RetryAfterSec != 120 || p.HasActiveWorker(1) {
		t.Fatalf("unexpected refusal: %+v", ae)
	}
	_, _, err = p.RunUsageCommand(context.Background(), TurnInput{AccountID: 1, AgyBin: p.bin, RequireProxy: true})
	wantACPError(t, err, 502, "PROXY_UNREACHABLE")
	if _, statErr := os.Stat(AccountDir(p.dir, 1)); !os.IsNotExist(statErr) {
		t.Fatal("a refused call touched the account directory")
	}
	in.ProxyURL = "socks5://127.0.0.1:1"
	if _, _, err := p.run(in); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentColdStartSharesOneWorker(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	p.setFlag("slow_start")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if text, _, err := p.run(p.input("MODE:echo hi")); err != nil || text != "hi" {
				t.Errorf("got %q, %v", text, err)
			}
		})
	}
	wg.Wait()
	if n := len(p.calls("initialize")); n != 1 {
		t.Fatalf("8 concurrent turns started %d workers", n)
	}
}

// Between session/new and session/prompt a turn has no registered stream yet, but its worker is in use.
func TestLeasedWorkerSurvivesHousekeeping(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{RecycleTurns: 1})
	p.setFlag("slow_session")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if _, _, err := p.run(p.input("MODE:echo hi")); err != nil {
				t.Error(err)
			}
		})
	}
	waitFor(t, "the worker", func() bool { return p.HasActiveWorker(1) })
	for range 20 {
		p.EvictIdle(time.Nanosecond, time.Now().Add(time.Hour))
		p.evictIdleToLimit(0, 0)
		time.Sleep(10 * time.Millisecond)
	}
	wg.Wait()
	waitFor(t, "recycling", func() bool { return !p.HasActiveWorker(1) })
}

func TestStaleTokenNeitherRestartsNorOverwrites(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	in := p.input("MODE:rotate rt-2")
	in.CredVersion = 5
	_, res, err := p.run(in)
	if err != nil || res.RotatedRefresh != "rt-2" || res.DiscoveredEmail != "found@example.com" {
		t.Fatalf("rotation not reported: %+v %v", res, err)
	}
	in.Request = textRequest("MODE:echo hi") // still carries rt-1
	if _, res, err = p.run(in); err != nil || res.RotatedRefresh != "rt-2" {
		t.Fatalf("a stale caller must learn the current token: %+v %v", res, err)
	}
	in.Tokens.RefreshToken, in.CredVersion = "rt-2", 6
	if _, res, err = p.run(in); err != nil || res.RotatedRefresh != "" {
		t.Fatalf("no rotation expected: %+v %v", res, err)
	}
	in.Tokens.RefreshToken, in.CredVersion = "rt-0", 4 // older than everything the worker has seen
	_, _, err = p.run(in)
	wantACPError(t, err, 503, "")
	if n := len(p.calls("initialize")); n != 1 {
		t.Fatalf("stale snapshots restarted the worker: %d starts", n)
	}

	p.EvictIdle(time.Nanosecond, time.Now().Add(time.Hour))
	in = p.input("MODE:rotatefail rt-3")
	in.Tokens.RefreshToken = "rt-2"
	_, _, err = p.run(in)
	if ae := wantACPError(t, err, 502, ""); ae.RotatedRefresh != "rt-3" {
		t.Fatalf("a failed turn must report the rotated token: %+v", ae)
	}
	p.EvictIdle(time.Nanosecond, time.Now().Add(time.Hour))
	in.Request = textRequest("MODE:echo hi")
	if _, res, err = p.run(in); err != nil || res.RotatedRefresh != "rt-3" {
		t.Fatalf("a restart put the dead token back: %+v %v", res, err)
	}
}

func TestCanceledTurnReportsRotation(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := p.ExecuteTurn(ctx, p.input("MODE:rotatehang rt-2"), func(TurnChunk) error { cancel(); return nil })
	if ae := wantACPError(t, err, 499, ""); ae.RotatedRefresh != "rt-2" || !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected cancel error: %+v", ae)
	}
}

func TestNewCredentialsLetRunningTurnFinish(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	started := make(chan struct{})
	var once sync.Once
	oldDone := make(chan error, 1)
	go func() {
		_, err := p.ExecuteTurn(context.Background(), p.input("MODE:slow 0.8"), func(TurnChunk) error {
			once.Do(func() { close(started) })
			return nil
		})
		oldDone <- err
	}()
	<-started
	in := p.input("MODE:echo new")
	in.Tokens.RefreshToken, in.CredVersion = "rt-new", 1
	if text, res, err := p.run(in); err != nil || text != "new" || res.RotatedRefresh != "" {
		t.Fatalf("got %q %+v %v", text, res, err)
	}
	// The old process writes its own token while it drains.
	home := AccountDir(p.dir, 1)
	if err := writeOAuthTokenDoc(oauthTokenPath(home), "", "rt-foreign", "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, res, err := p.run(in); err != nil || res.RotatedRefresh != "" {
		t.Fatalf("the predecessor's token was reported as a rotation: %+v %v", res, err)
	}
	if err := <-oldDone; err != nil {
		t.Fatalf("the running turn was interrupted: %v", err)
	}
	waitFor(t, "the token file to be restored", func() bool {
		return readDiskToken(home).rotatedFrom("rt-new") == ""
	})
	if n := len(p.calls("initialize")); n != 2 {
		t.Fatalf("want 2 workers, got %d", n)
	}
}

func TestProxyFailureRetiresOnlyTheFailedWorker(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	_, _, err := p.run(p.input("MODE:logfail proxyconnect tcp: dial refused"))
	wantACPError(t, err, 502, "PROXY_UNREACHABLE")
	if p.HasActiveWorker(1) {
		t.Fatal("the worker behind a dead proxy stayed in service")
	}
	if _, _, err := p.run(p.input("MODE:echo hi")); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	current := p.workers[1]
	p.mu.Unlock()
	p.retireWorker(&worker{accountID: 1})
	if !current.alive.Load() || !p.HasActiveWorker(1) {
		t.Fatal("retiring an old worker removed its successor")
	}
}

func TestAccountRemovedDuringStart(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	p.setFlag("slow_start")
	done := make(chan error, 1)
	go func() {
		_, _, err := p.run(p.input("MODE:echo hi"))
		done <- err
	}()
	dir := AccountDir(p.dir, 1)
	waitFor(t, "the start", func() bool { _, err := os.Stat(filepath.Join(dir, "calls.jsonl")); return err == nil })
	p.RemoveAccount(1, true)
	if err := <-done; err == nil {
		t.Fatal("a turn ran on a removed account")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) || p.HasActiveWorker(1) {
		t.Fatal("the removed account's token directory came back")
	}
}

func TestAccountEnvironmentIsPrivate(t *testing.T) {
	home, err := PrepareAccountHome(t.TempDir(), 1, TokenSync{RefreshToken: "rt"})
	if err != nil {
		t.Fatal(err)
	}
	env := BuildAccountEnv(home.HomeDir, "", "", "", home.Profile)
	for _, name := range []string{"TMPDIR", "TMP", "TEMP", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
		found := false
		for _, kv := range env {
			found = found || strings.HasPrefix(kv, name+"="+home.HomeDir+string(filepath.Separator))
		}
		if !found {
			t.Errorf("%s does not point into the account directory", name)
		}
	}
	if st, err := os.Stat(filepath.Join(home.HomeDir, "tmp")); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o700) {
		t.Fatalf("tmp: %v %v", st, err)
	}
	path := filepath.Join(home.HomeDir, "f.json")
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if err := writeJSONAtomic(path, map[string]string{"k": strings.Repeat("v", 4096)}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	st, err := os.Stat(path)
	leftovers, _ := filepath.Glob(filepath.Join(home.HomeDir, ".tmp-*"))
	if err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) || len(leftovers) != 0 {
		t.Fatalf("atomic write: %v %v %v", st, err, leftovers)
	}
}

// A process that exited by itself leaves the pool at the next housekeeping, and does not count against the limit.
func TestHousekeepingRemovesDeadWorkers(t *testing.T) {
	t.Parallel()
	for name, housekeep := range map[string]func(*fakePool) int{
		"idle":  func(p *fakePool) int { return p.EvictIdle(time.Hour, time.Now()) },
		"limit": func(p *fakePool) int { return p.evictIdleToLimit(1, 2) },
	} {
		p := newFakePool(t, PoolConfig{})
		for _, id := range []int64{1, 2} {
			in := p.input("MODE:echo hi")
			in.AccountID = id
			if _, _, err := p.run(in); err != nil {
				t.Fatal(err)
			}
		}
		p.mu.Lock()
		dead := p.workers[1]
		p.mu.Unlock()
		if err := killProcessGroup(dead.cmd); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the exit", func() bool { return !dead.alive.Load() })

		if n := housekeep(p); n != 0 {
			t.Errorf("%s: %d live workers were stopped", name, n)
		}
		p.mu.Lock()
		_, kept := p.workers[1]
		left := len(p.workers)
		p.mu.Unlock()
		if kept || left != 1 || !p.HasActiveWorker(2) {
			t.Errorf("%s: dead worker kept = %v, %d workers", name, kept, left)
		}
		waitFor(t, "the dead worker to leave", func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return len(p.draining) == 0
		})
	}
}
