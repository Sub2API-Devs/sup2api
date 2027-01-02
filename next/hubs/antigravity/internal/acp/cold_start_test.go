package acp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
)

// The account changes while a worker of its former credentials still starts, and a /usage command with the new ones
// follows at once. The fake agy stores its former token during the start and ignores SIGTERM.
func usageAfterChangeDuringStart(t *testing.T, writes bool, startup, usage string) {
	t.Helper()
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	writeOld := "pass"
	if writes {
		writeOld = `rotate("rt-OLD")`
	}
	script := strings.Replace(fakeAgy, `        if flag("slow_start"): time.sleep(0.3)`, `        time.sleep(0.5)
        try: `+writeOld+`
        except OSError: pass
        time.sleep(`+startup+`)`, 1)
	script = strings.Replace(script, "import json, os, sys, threading, time\n", `import json, os, signal, sys, threading, time
if sys.argv[1] == "-p":
    time.sleep(`+usage+`)
    print("{}")
    sys.exit(0)
signal.signal(signal.SIGTERM, signal.SIG_IGN)
`, 1)
	if strings.Count(script, "SIG_IGN") != 1 || strings.Count(script, "except OSError: pass") != 1 {
		t.Fatal("the fake agy has changed")
	}
	agytest.WriteExecutable(t, p.bin, script)
	old := p.input("MODE:echo hi")
	old.Tokens.RefreshToken, old.CredVersion = "rt-OLD", 1
	done := make(chan error, 1)
	go func() {
		_, _, err := p.run(old)
		done <- err
	}()
	dir := AccountDir(p.dir, 1)
	waitFor(t, "the start", func() bool { _, err := os.Stat(filepath.Join(dir, "calls.jsonl")); return err == nil })
	p.AdvanceAccount(1, 2, true)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("account directory right after the change: %v", err)
	}

	fresh := p.input("")
	fresh.Tokens.RefreshToken, fresh.CredVersion = "rt-NEW", 2
	_, home, err := p.RunUsageCommand(context.Background(), fresh)
	if err != nil || home.RotatedRefresh != "" {
		t.Errorf("new /usage: %+v, %v", home, err)
	}
	wantACPError(t, <-done, 503, "")
	if raw := diskToken(t, p); !strings.Contains(raw, `"rt-NEW"`) {
		t.Errorf("token file: %s", raw)
	}
}

func TestColdStartWritesUnderNewUsage(t *testing.T) {
	usageAfterChangeDuringStart(t, true, "0.7", "0.8")
}

func TestColdStartWipesNewUsage(t *testing.T) {
	usageAfterChangeDuringStart(t, false, "0.5", "1.5")
}

// A replaced or evicted worker can write its token file until its process is gone, so a change waits for it.
func TestAccountChangeWaitsForStoppingWorker(t *testing.T) {
	t.Parallel()
	for name, retire := range map[string]func(*fakePool, *worker){
		"retired": func(p *fakePool, w *worker) { p.retireWorker(w) },
		"evicted": func(p *fakePool, _ *worker) {
			go p.EvictIdle(time.Nanosecond, time.Now().Add(time.Hour))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newFakePool(t, PoolConfig{})
			script := strings.Replace(fakeAgy, "home = os", "import signal\nsignal.signal(signal.SIGTERM, signal.SIG_IGN)\nhome = os", 1)
			script += "\ntime.sleep(60)\n" // outlives its stdin
			agytest.WriteExecutable(t, p.bin, script)
			if _, _, err := p.run(p.input("MODE:echo hi")); err != nil {
				t.Fatal(err)
			}
			p.mu.Lock()
			w := p.workers[1]
			p.mu.Unlock()
			retire(p, w)
			waitFor(t, "the worker to leave service", func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.workers[1] == nil })
			p.AdvanceAccount(1, 2, true)
			if !w.exited() {
				t.Fatal("the former process outlived the change of the account")
			}
		})
	}
}

func TestCloseEndsStartsAndUsage(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	agytest.WriteExecutable(t, p.bin, "#!/usr/bin/env python3\nimport os, sys, time\nopen(os.path.join(os.environ['HOME'], 'running' + (sys.argv[1] if len(sys.argv) > 1 else '')), 'w').close()\ntime.sleep(60)\n")
	errs := make(chan error, 2)
	go func() { _, _, err := p.run(p.input("hi")); errs <- err }()
	go func() { _, _, err := p.RunUsageCommand(context.Background(), p.input("")); errs <- err }()
	waitFor(t, "both processes", func() bool {
		found, _ := filepath.Glob(filepath.Join(AccountDir(p.dir, 1), "running*"))
		return len(found) == 2
	})
	_ = p.Close(context.Background())
	for range cap(errs) {
		wantACPError(t, <-errs, 503, "")
	}
	_, _, err := p.RunUsageCommand(context.Background(), p.input(""))
	wantACPError(t, err, 503, "")
}
