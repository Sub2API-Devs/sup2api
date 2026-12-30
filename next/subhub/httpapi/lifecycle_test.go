package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

// A handler of an upgraded WebSocket outlives http.Server.Shutdown, so it can call Go at any point of Shutdown. Once
// Shutdown has returned nil the store is closed: no task may still run, and none may start.
func TestAsyncRunnerConcurrentWithShutdown(t *testing.T) {
	const rounds, callers = 2000, 4
	for round := range rounds {
		a := NewAsyncRunner()
		var running, late atomic.Int64
		var drained atomic.Bool
		task := func(context.Context) {
			running.Add(1)
			defer running.Add(-1)
			runtime.Gosched()
			if drained.Load() {
				late.Add(1)
			}
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range callers {
			wg.Go(func() {
				<-start
				for range 4 {
					a.Go(task)
				}
			})
		}
		close(start)
		if err := a.Shutdown(context.Background()); err != nil {
			t.Fatalf("round %d: Shutdown: %v", round, err)
		}
		left := running.Load()
		drained.Store(true)
		wg.Wait()
		a.wg.Wait() // every caller has returned: collect whatever slipped through
		if left != 0 || late.Load() != 0 {
			t.Fatalf("round %d: after Shutdown returned, %d tasks were running and %d ran later", round, left, late.Load())
		}
	}
}

func TestAsyncRunnerDropsWhenFullAndAllowsNesting(t *testing.T) {
	a := NewAsyncRunner()
	release := make(chan struct{})
	var ran atomic.Int64
	for range asyncSlots {
		a.Go(func(context.Context) {
			<-release
			ran.Add(1)
		})
	}
	a.Go(func(context.Context) { ran.Add(1000) }) // no free slot: dropped, not queued
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := a.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown with blocked tasks = %v, want deadline exceeded", err)
	}
	close(release)
	for range 2 { // Shutdown can be repeated
		if err := a.Shutdown(context.Background()); err != nil {
			t.Fatalf("repeated Shutdown: %v", err)
		}
	}
	if got := ran.Load(); got != asyncSlots {
		t.Fatalf("ran = %d, want %d", got, asyncSlots)
	}

	a = NewAsyncRunner()
	done := make(chan struct{})
	a.Go(func(context.Context) { a.Go(func(context.Context) { close(done) }) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a task starting another one deadlocked")
	}
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

type fakeConn struct {
	code   atomic.Int64
	forced atomic.Bool
	hang   chan struct{} // Close blocks until CloseNow when set
	once   sync.Once
}

func (c *fakeConn) Close(code websocket.StatusCode, _ string) error {
	c.code.Store(int64(code))
	if c.hang != nil {
		<-c.hang
	}
	return nil
}

func (c *fakeConn) CloseNow() error {
	c.forced.Store(true)
	if c.hang != nil {
		c.once.Do(func() { close(c.hang) })
	}
	return nil
}

func TestWSRegistryLimitsAndRevokes(t *testing.T) {
	r := NewWSRegistry()
	first, ok := r.Reserve(7, 70, 2)
	if !ok {
		t.Fatal("first reservation refused")
	}
	second, _ := r.Reserve(7, 71, 2)
	if _, ok := r.Reserve(7, 72, 2); ok {
		t.Fatal("the account limit was exceeded")
	}
	other, ok := r.Reserve(8, 80, 2)
	if !ok {
		t.Fatal("another account shares the limit")
	}

	// A revoked session closes both sides, by force when one of them hangs.
	down, up := &fakeConn{}, &fakeConn{hang: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !first.AttachDownstream(cancel, down) || !first.BindUpstream(up) {
		t.Fatal("a live session was reported revoked")
	}
	r.RevokeAPIKey(70)
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the revoked session still runs")
	}
	if down.code.Load() != int64(websocket.StatusPolicyViolation) || up.code.Load() != int64(websocket.StatusNormalClosure) || !up.forced.Load() {
		t.Fatalf("close codes = %d/%d, forced = %v", down.code.Load(), up.code.Load(), up.forced.Load())
	}
	if countSessions(r, 7) != 1 {
		t.Fatalf("count = %d, want 1", countSessions(r, 7))
	}

	// Revoked while still dialing upstream: the late connection is closed.
	r.RevokeAccount(7)
	late := &fakeConn{}
	if second.Bind(func() {}, nil, late) || late.code.Load() != int64(websocket.StatusNormalClosure) {
		t.Fatal("a connection bound after the revocation stayed open")
	}
	if !other.Bind(func() {}, &fakeConn{}, &fakeConn{}) {
		t.Fatal("another account's session was revoked")
	}
	other.Release()
	other.Release()
	if countSessions(r, 8) != 0 {
		t.Fatal("a released slot is still counted")
	}
}

// A request already inside its handler can reserve its slot after Shutdown revoked the sessions: it must be cut off
// like the ones before it.
func TestWSSessionReservedAfterShutdownIsRevoked(t *testing.T) {
	r := NewWSRegistry()
	before, _ := r.Reserve(7, 0, 1)
	r.Shutdown()
	after, ok := r.Reserve(7, 0, 1)
	if !ok {
		t.Fatal("a late reservation must not be reported as a capacity problem")
	}
	for name, h := range map[string]*WSHandle{"before": before, "after": after} {
		ctx, cancel := context.WithCancel(context.Background())
		if h.AttachDownstream(cancel, nil) || ctx.Err() == nil {
			t.Errorf("%s: session still accepted after Shutdown", name)
		}
		cancel()
		h.Release()
	}
	if n := countSessions(r, 7); n != 0 {
		t.Errorf("%d sessions left in the registry", n)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestRunServerStopsEverythingInOrder(t *testing.T) {
	mr := miniredis.RunT(t)
	vk := valkey.New(redis.NewClient(&redis.Options{Addr: mr.Addr()}), valkey.Options{DefaultPrefix: "h:", LeaseKey: "lease"})
	proc := NewProcess()
	defer proc.Stop()
	lease, err := vk.StartSingletonLeaseGuard(context.Background(), "me", time.Minute, nil, proc.Fence)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var order []string
	step := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, name)
	}
	inHandler := make(chan struct{})
	addr := freeAddr(t)
	done := make(chan error, 1)
	go func() {
		done <- RunServer(proc, RunOptions{
			ServiceName: "acme-hub", Addr: addr, Lease: lease, Valkey: vk,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				close(inHandler)
				time.Sleep(100 * time.Millisecond)
				step("request")
				_, _ = w.Write([]byte("ok"))
			}),
			Closers: []Closer{
				{Name: "api", Close: func(context.Context) error { step("api"); return errors.New("only a warning") }},
				CloseFunc("store", func() error {
					step("store")
					if !mr.Exists("lease") {
						step("lease was already gone")
					}
					return nil
				}),
			},
		})
	}()

	answer := make(chan string, 1)
	go func() {
		for range 100 {
			resp, err := http.Get("http://" + addr)
			if err != nil {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			answer <- string(body)
			return
		}
		answer <- "unreachable"
	}()
	select {
	case <-inHandler:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never answered")
	}
	proc.stop() // what a signal does
	if err := <-done; err != nil {
		t.Fatalf("RunServer = %v after a signal", err)
	}
	if got := <-answer; got != "ok" {
		t.Fatalf("the running request was cut off: %q", got)
	}
	if want := []string{"request", "api", "store"}; !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if mr.Exists("lease") {
		t.Fatal("the lease was not released")
	}
	if err := vk.Ping(context.Background()); err == nil {
		t.Fatal("the Valkey client is still open")
	}
}

func TestRunServerReportsAListenerFailureAndACleanStop(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	closed := 0
	opts := RunOptions{Addr: busy.Addr().String(), Handler: http.NotFoundHandler(), Closers: []Closer{CloseFunc("x", func() error { closed++; return nil })}}
	proc := NewProcess()
	if err := RunServer(proc, opts); err == nil {
		t.Fatal("a taken port was not reported")
	}
	proc.Stop() // like a signal: the end without a reason
	opts.Addr = "127.0.0.1:0"
	if err := RunServer(proc, opts); err != nil {
		t.Fatal(fmt.Errorf("clean stop: %w", err))
	}
	if closed != 2 {
		t.Fatalf("closers ran %d times, want 2", closed)
	}
}

// A fenced instance must not go on using the accounts: another one may have started.
func TestFencedServerBreaksOffRunningCalls(t *testing.T) {
	proc := NewProcess()
	defer proc.Stop()
	lost := errors.New("lease lost to instance b")
	started, ended := make(chan struct{}), make(chan struct{})
	addr, done := freeAddr(t), make(chan error, 1)
	var logged bytes.Buffer
	var budget time.Duration
	go func() {
		done <- RunServer(proc, RunOptions{
			ServiceName: "acme-hub", Addr: addr, Logger: slog.New(slog.NewTextHandler(&logged, nil)),
			Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				close(started)
				<-r.Context().Done()
				close(ended)
			}),
			Closers: []Closer{{Name: "store", Close: func(ctx context.Context) error {
				deadline, _ := ctx.Deadline()
				budget = time.Until(deadline)
				return nil
			}}},
		})
	}()
	go func() {
		for range 100 {
			if resp, err := http.Get("http://" + addr); err == nil {
				_ = resp.Body.Close()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never answered")
	}
	begin := time.Now()
	proc.Fence(lost)
	if err := <-done; !errors.Is(err, lost) {
		t.Fatalf("RunServer = %v, want the fencing reason", err)
	}
	if took := time.Since(begin); took > drainTimeout/2 {
		t.Errorf("the fenced server took %s to stop", took)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("the running call went on")
	}
	if budget < closeTimeout/2 || !strings.Contains(logged.String(), lost.Error()) {
		t.Errorf("closers had %s; log:\n%s", budget, logged.String())
	}
}

func countSessions(r *WSRegistry, accountID int64) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.countLocked(accountID)
}
