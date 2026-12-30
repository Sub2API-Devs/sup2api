package hubcore

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memBackend struct {
	mu       sync.Mutex
	tokens   map[int64]TokenState
	rejected map[int64]string
	saves    int
}

func (b *memBackend) LoadTokens(_ context.Context, id int64) (AccountView, TokenState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tok, ok := b.tokens[id]
	if !ok {
		return AccountView{}, TokenState{}, errors.New("no such account")
	}
	return AccountView{ID: id}, tok, nil
}

func (b *memBackend) SaveTokens(ctx context.Context, id int64, used string, next TokenState, _ RefreshOutput) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.tokens[id].RefreshToken != used {
		return ErrCredentialsChanged
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	b.tokens[id] = next
	b.saves++
	return nil
}

func (b *memBackend) MarkRefreshRejected(_ context.Context, id int64, used, reason string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.tokens[id].RefreshToken != used {
		return ErrCredentialsChanged
	}
	b.rejected[id] = reason
	return nil
}

func (b *memBackend) set(id int64, tok TokenState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokens[id] = tok
}

type refreshRig struct {
	*TokenRefresher
	backend *memBackend
	now     time.Time
	calls   atomic.Int64
	lost    []int64
	answer  func(RefreshInput) (RefreshOutput, error)
}

func newRefreshRig(t *testing.T) *refreshRig {
	t.Helper()
	rig := &refreshRig{
		backend: &memBackend{tokens: map[int64]TokenState{}, rejected: map[int64]string{}},
		now:     time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC),
	}
	rig.answer = func(RefreshInput) (RefreshOutput, error) {
		return RefreshOutput{AccessToken: "at-new", NewRefreshToken: "rt-new", ExpiresAt: rig.now.Add(time.Hour)}, nil
	}
	r, err := NewTokenRefresher(TokenRefresherConfig{
		Backend: rig.backend,
		Refresh: func(_ context.Context, in RefreshInput) (RefreshOutput, error) {
			rig.calls.Add(1)
			return rig.answer(in)
		},
		Now:          func() time.Time { return rig.now },
		OnAccessLost: func(_ context.Context, id int64) { rig.lost = append(rig.lost, id) },
	})
	if err != nil {
		t.Fatal(err)
	}
	rig.TokenRefresher = r
	return rig
}

func rejectAnswer(RefreshInput) (RefreshOutput, error) {
	return RefreshOutput{}, &RefreshError{Kind: RefreshAuthRejected, Message: "revoked"} // no AccountID, as a Provider may leave it
}

func TestRefresherSharesOneCallAndKeepsAnUnrotatedRefreshToken(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	rig.backend.set(1, TokenState{AccessToken: "at", RefreshToken: "rt", ExpiresAt: rig.now.Add(time.Minute)})
	release := make(chan struct{})
	rig.answer = func(in RefreshInput) (RefreshOutput, error) {
		<-release
		if in.RefreshToken != "rt" || in.Account.ID != 1 || in.Reason != RefreshProactive {
			t.Errorf("input = %+v", in)
		}
		return RefreshOutput{AccessToken: "at2", ExpiresAt: rig.now.Add(time.Hour)}, nil
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if tok, err := rig.EnsureValid(context.Background(), 1); err != nil || tok.AccessToken != "at2" || tok.RefreshToken != "rt" {
				t.Errorf("EnsureValid = %+v, %v", tok, err)
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	// Callers that loaded the old token but came after the first flight reuse its result.
	if n := rig.calls.Load(); n != 1 || rig.backend.saves != 1 {
		t.Fatalf("upstream calls = %d, saves = %d; want 1", n, rig.backend.saves)
	}
}

func TestRefresherLeavesARefusedTokenAloneUntilItExpires(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	rig.answer = rejectAnswer
	expiry := rig.now.Add(2 * time.Minute)
	rig.backend.set(7, TokenState{AccessToken: "at", RefreshToken: "rt", ExpiresAt: expiry})

	for range 3 { // the early refresh is refused once, the current token keeps working
		if tok, err := rig.EnsureValid(context.Background(), 7); err != nil || tok.AccessToken != "at" {
			t.Fatalf("EnsureValid = %+v, %v", tok, err)
		}
	}
	if n := rig.calls.Load(); n != 1 {
		t.Fatalf("upstream calls = %d, want 1", n)
	}
	if rig.backend.rejected[7] != "revoked" || len(rig.lost) != 0 {
		t.Fatalf("rejected = %v, access lost = %v; the sessions must survive", rig.backend.rejected, rig.lost)
	}

	rig.now = expiry.Add(time.Second)
	if _, err := rig.EnsureValid(context.Background(), 7); !IsAuthRejected(err) {
		t.Fatalf("after expiry: err = %v", err)
	}
	if rig.calls.Load() != 2 || len(rig.lost) != 1 || rig.lost[0] != 7 {
		t.Fatalf("calls = %d, access lost = %v", rig.calls.Load(), rig.lost)
	}

	// New credentials are tried at once.
	rig.now = expiry.Add(-time.Minute)
	rig.backend.set(7, TokenState{AccessToken: "at", RefreshToken: "rt-reauthorized", ExpiresAt: expiry})
	if !rig.NeedsRefresh(7, TokenState{AccessToken: "at", RefreshToken: "rt-reauthorized", ExpiresAt: expiry}, 5*time.Minute) {
		t.Error("the refusal of the old refresh token blocks the new one")
	}
}

func TestRefresherRecoversFromUnauthorized(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	rig.backend.set(1, TokenState{AccessToken: "at", RefreshToken: "rt", ExpiresAt: rig.now.Add(time.Hour)})
	for range 2 { // the second caller finds the token already replaced
		if tok, err := rig.Recover(context.Background(), 1, "at"); err != nil || tok.AccessToken != "at-new" || tok.RefreshToken != "rt-new" {
			t.Fatalf("Recover = %+v, %v", tok, err)
		}
	}
	if n := rig.calls.Load(); n != 1 {
		t.Fatalf("upstream calls = %d, want 1", n)
	}
	rig.answer = rejectAnswer
	if _, err := rig.Recover(context.Background(), 1, "at-new"); !IsAuthRejected(err) || len(rig.lost) != 1 {
		t.Fatalf("refused recovery: err = %v, access lost = %v", err, rig.lost)
	}
}

func TestRefresherErrors(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	ctx := context.Background()
	rig.backend.set(1, TokenState{AccessToken: "at", ExpiresAt: rig.now.Add(-time.Hour)})
	if _, err := rig.Refresh(ctx, 1, RefreshForced); !IsAuthRejected(err) || rig.calls.Load() != 0 {
		t.Errorf("no refresh token: err = %v, calls = %d", err, rig.calls.Load())
	}
	rig.backend.set(1, TokenState{RefreshToken: "rt"})
	rig.answer = func(RefreshInput) (RefreshOutput, error) { return RefreshOutput{}, errors.New("connection reset") }
	_, err := rig.EnsureValid(ctx, 1)
	var re *RefreshError
	if !errors.As(err, &re) || re.Kind != RefreshTransient || re.HubError().HTTPStatus != 503 || re.HubError().Code != CodeUpstreamRefreshTransient {
		t.Errorf("transient failure: err = %v", err)
	}
	rig.answer = func(RefreshInput) (RefreshOutput, error) { return RefreshOutput{}, nil }
	if _, err := rig.EnsureValid(ctx, 1); err == nil {
		t.Error("an answer without an access token was accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := rig.Refresh(canceled, 1, RefreshForced); err == nil {
		t.Error("a canceled caller got a token")
	}
	if _, err := NewTokenRefresher(TokenRefresherConfig{}); err == nil {
		t.Error("an incomplete configuration was accepted")
	}
}

func TestRefresherKeepsANewAuthorization(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]func(*refreshRig) (RefreshOutput, error){
		"refreshed": func(rig *refreshRig) (RefreshOutput, error) {
			return RefreshOutput{AccessToken: "at-stale", NewRefreshToken: "rt-stale", ExpiresAt: rig.now.Add(time.Hour)}, nil
		},
		"refused": func(*refreshRig) (RefreshOutput, error) { return rejectAnswer(RefreshInput{}) },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newRefreshRig(t)
			rig.backend.set(1, TokenState{AccessToken: "at", RefreshToken: "rt", ExpiresAt: rig.now.Add(-time.Minute)})
			fresh := TokenState{AccessToken: "at-login", RefreshToken: "rt-login", ExpiresAt: rig.now.Add(time.Hour)}
			rig.answer = func(RefreshInput) (RefreshOutput, error) {
				rig.backend.set(1, fresh) // the operator authorizes the account while the refresh is on its way
				return answer(rig)
			}
			tok, err := rig.Refresh(t.Context(), 1, RefreshUnauthorized)
			if name == "refreshed" && (err != nil || tok != fresh) {
				t.Errorf("Refresh = %+v, %v; want the new tokens", tok, err)
			}
			if name == "refused" && (!errors.Is(err, ErrCredentialsChanged) || IsAuthRejected(err)) {
				t.Errorf("err = %v, want a transient one", err)
			}
			if _, cur, _ := rig.backend.LoadTokens(t.Context(), 1); cur != fresh || len(rig.backend.rejected) != 0 || len(rig.lost) != 0 {
				t.Errorf("stored = %+v, rejected = %v, access lost = %v", cur, rig.backend.rejected, rig.lost)
			}
			if rig.wasRejected(1, "rt") || rig.wasRejected(1, "rt-login") {
				t.Error("the refusal is remembered")
			}
		})
	}
}

func TestRefresherCloseWaitsUntilTheTokensAreSaved(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	rig.backend.set(1, TokenState{AccessToken: "at", RefreshToken: "rt", ExpiresAt: rig.now.Add(-time.Minute)})
	rig.backend.set(2, TokenState{AccessToken: "at", RefreshToken: "rt", ExpiresAt: rig.now.Add(time.Minute)})
	started, release := make(chan struct{}), make(chan struct{})
	rig.answer = func(RefreshInput) (RefreshOutput, error) {
		close(started)
		<-release
		return RefreshOutput{AccessToken: "at-new", NewRefreshToken: "rt-new", ExpiresAt: rig.now.Add(time.Hour)}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	gaveUp := make(chan error, 1)
	go func() {
		_, err := rig.EnsureValid(ctx, 1)
		gaveUp <- err
	}()
	<-started
	cancel()
	if err := <-gaveUp; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller = %v", err)
	}
	short, cancelShort := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancelShort()
	if err := rig.Close(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v while a refresh runs", err)
	}
	if _, err := rig.Refresh(t.Context(), 2, RefreshForced); err == nil || IsAuthRejected(err) {
		t.Errorf("a refresh after Close = %v, want a transient error", err)
	}
	if tok, err := rig.EnsureValid(t.Context(), 2); err != nil || tok.AccessToken != "at" {
		t.Errorf("EnsureValid after Close = %+v, %v; the token still works", tok, err)
	}
	closed := make(chan error, 1)
	go func() { closed <- rig.Close(t.Context()) }()
	close(release)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if _, cur, _ := rig.backend.LoadTokens(t.Context(), 1); cur.RefreshToken != "rt-new" || rig.calls.Load() != 1 {
		t.Errorf("stored = %+v after %d calls", cur, rig.calls.Load())
	}
}

// A slow upstream must not use up the time for saving what it answered.
func TestRefresherSavesALateAnswer(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	rig.cfg.Timeout = time.Millisecond
	rig.backend.set(1, TokenState{RefreshToken: "rt"})
	rig.answer = func(RefreshInput) (RefreshOutput, error) {
		time.Sleep(10 * time.Millisecond)
		return RefreshOutput{AccessToken: "at-new", NewRefreshToken: "rt-new", Platform: "extra"}, nil
	}
	if tok, err := rig.Refresh(t.Context(), 1, RefreshForced); err != nil || tok.RefreshToken != "rt-new" || tok.Platform != "extra" {
		t.Errorf("Refresh = %+v, %v", tok, err)
	}
}

func TestGenerations(t *testing.T) {
	t.Parallel()
	var g Generations
	n := g.Current(1)
	wrote := 0
	write := func() { wrote++ }
	if !g.WhileCurrent(1, n, write) || wrote != 1 {
		t.Error("a current call was dropped")
	}
	failed := errors.New("failed")
	forget := func(uint64) { t.Error("forgot an account that did not change") }
	if err := g.Advance(1, func() (bool, error) { return true, failed }, forget); !errors.Is(err, failed) {
		t.Errorf("Advance = %v", err)
	}
	if err := g.Advance(1, func() (bool, error) { return false, nil }, forget); err != nil || g.Current(1) != n {
		t.Errorf("Advance = %v, generation %d", err, g.Current(1))
	}
	var next uint64
	if err := g.Advance(1, func() (bool, error) { return true, nil }, func(m uint64) { next = m }); err != nil || next != g.Current(1) || next == n {
		t.Errorf("Advance = %v, generation %d", err, next)
	}
	if g.WhileCurrent(1, n, write) || wrote != 1 || !g.WhileCurrent(2, g.Current(2), write) {
		t.Error("a late result was written, or another account was affected")
	}
}
