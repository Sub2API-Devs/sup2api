package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
)

const deadProxy = "socks5h://user:secret-pw@127.0.0.1:1"

func newOfficialPool(t *testing.T) (*Pool, *agytest.CLI) {
	t.Helper()
	cli := agytest.New(t)
	p := NewPool(PoolConfig{StateDir: t.TempDir(), ReapInterval: time.Hour})
	t.Cleanup(func() {
		_ = p.Close(context.Background())
		wantNoStaging(t, p)
	})
	return p, cli
}

func wantNoStaging(t *testing.T, p *Pool) {
	t.Helper()
	entries, err := os.ReadDir(stagingRoot(p.stateDir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, ent := range entries {
		t.Errorf("left behind: %s", ent.Name())
	}
}

func startLogin(t *testing.T, p *Pool, cli *agytest.CLI, change func(*LoginInput)) LoginPrompt {
	t.Helper()
	in := LoginInput{SessionID: "login-session-1", AgyBin: cli.Bin}
	if change != nil {
		change(&in)
	}
	prompt, err := p.StartLoginSession(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return prompt
}

func TestLoginOnATerminal(t *testing.T) {
	t.Parallel()
	p, cli := newOfficialPool(t)
	prompt := startLogin(t, p, cli, func(in *LoginInput) { in.ProxyURL = "socks5://user:pw@proxy.test:1080" })
	if !strings.HasPrefix(prompt.State, "state-") || prompt.RedirectURI != "https://antigravity.google/oauth-callback" || !strings.HasSuffix(prompt.AuthorizeURL, "state="+prompt.State) {
		t.Fatalf("prompt %+v", prompt)
	}
	home := filepath.Join(p.stateDir, "oauth-staging", "login-session-1")
	if info, err := os.Stat(home); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("staging home: %v %v", info, err)
	}
	account, err := p.CompleteLoginSession(context.Background(), "login-session-1", "code-1")
	if err != nil {
		t.Fatal(err)
	}
	if account.RefreshToken != "1//0gLogin-code-1" || account.AccessToken != "at_login" || time.Until(account.ExpiresAt) < 30*time.Minute ||
		account.Email != "user@example.com" || account.ProjectID != "synth-project-1" || account.PlanType != "g1-ultra-tier" {
		t.Fatalf("account %+v", account)
	}
	wantNoStaging(t, p)
	for _, kind := range []string{"login", "acp"} {
		calls := cli.Calls(kind)
		if len(calls) != 1 || calls[0].Proxy != "socks5://user:pw@proxy.test:1080" || calls[0].Home != home || !strings.Contains(strings.Join(calls[0].Args, " "), "--disable-telemetry") {
			t.Fatalf("%s calls: %+v", kind, calls)
		}
	}
	if _, err := p.CompleteLoginSession(context.Background(), "login-session-1", "code-1"); !errors.Is(err, ErrLoginSessionGone) {
		t.Fatalf("second exchange: %v", err)
	}
}

// The proxy belongs to the user: agy gets it as it was configured, its scheme included.
func TestProxyReachesAgyVerbatim(t *testing.T) {
	t.Parallel()
	for i, proxy := range []string{"http://u:p@h.test:3128", "https://u:p@h.test:3129", "socks5://u:p@h.test:1080", "socks5h://u:p@h.test:1080", "SOCKS5://h.test:1080"} {
		env := BuildAccountEnv("/home/x", " "+proxy+" ", "", "", StealthProfile{})
		for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "https_proxy", "http_proxy", "all_proxy"} {
			if !slices.Contains(env, name+"="+proxy) {
				t.Errorf("%s is not %s", name, proxy)
			}
		}
		p, cli := newOfficialPool(t)
		in := officialInput(cli, int64(i+1), proxy)
		if _, err := p.ExecuteTurn(context.Background(), in, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.RunUsageCommand(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"acp", "usage"} {
			if calls := cli.Calls(kind); len(calls) != 1 || calls[0].Proxy != proxy {
				t.Errorf("%s with %s: %+v", kind, proxy, calls)
			}
		}
	}
}

func TestLoginFailures(t *testing.T) {
	t.Parallel()
	p, cli := newOfficialPool(t)
	_, err := p.StartLoginSession(context.Background(), LoginInput{SessionID: "dead-proxy", AgyBin: cli.Bin, ProxyURL: deadProxy})
	wantACPError(t, err, 502, "PROXY_UNREACHABLE")
	wantNoStaging(t, p)
	_, err = p.StartLoginSession(context.Background(), LoginInput{SessionID: "../escape", AgyBin: cli.Bin})
	wantACPError(t, err, 400, "")

	startLogin(t, p, cli, nil)
	_, err = p.CompleteLoginSession(context.Background(), "login-session-1", "bad-code-77")
	if ae := wantACPError(t, err, 400, ReasonLoginFailed); strings.Contains(ae.Message, "bad-code-77") || !strings.Contains(ae.Message, "Malformed auth code") {
		t.Fatalf("message %q", ae.Message)
	}
	wantNoStaging(t, p)

	cli.Set(func(b *agytest.Behavior) { b.LoginError = "agy is out of order" })
	_, err = p.StartLoginSession(context.Background(), LoginInput{SessionID: "no-prompt", AgyBin: cli.Bin})
	wantACPError(t, err, 400, ReasonLoginFailed)
	wantNoStaging(t, p)

	cli.Set(func(b *agytest.Behavior) { b.LoginError = "" })
	startLogin(t, p, cli, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err = p.CompleteLoginSession(ctx, "login-session-1", "hang")
	wantACPError(t, err, 504, "")
	wantNoStaging(t, p)
}

// Every reason to give up a waiting login kills its process and deletes its home at once.
func TestWaitingLoginIsEnded(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(p *Pool){
		"aborted":            func(p *Pool) { p.AbortLoginSession("login-session-1") },
		"account changed":    func(p *Pool) { p.AdvanceAccount(7, 2, true) },
		"account deleted":    func(p *Pool) { p.RemoveAccount(7, true) },
		"proxy now required": func(p *Pool) { p.SetRequireProxy(true) },
		"shutdown":           func(p *Pool) { _ = p.Close(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, cli := newOfficialPool(t)
			startLogin(t, p, cli, func(in *LoginInput) { in.AccountID = 7 })
			pid := cli.Calls("login")[0].PID
			end(p)
			waitFor(t, "the login process to end", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
			waitFor(t, "the staging home to go", func() bool {
				entries, _ := os.ReadDir(stagingRoot(p.stateDir))
				return len(entries) == 0
			})
			if _, err := p.CompleteLoginSession(context.Background(), "login-session-1", "code-1"); !errors.Is(err, ErrLoginSessionGone) {
				t.Fatalf("exchange afterwards: %v", err)
			}
		})
	}
}

func TestDiscoverAccount(t *testing.T) {
	t.Parallel()
	p, cli := newOfficialPool(t)
	discover := func(change func(*DiscoverInput)) (*DiscoveredAccount, error) {
		in := DiscoverInput{AgyBin: cli.Bin, RefreshToken: "1//0gImported"}
		if change != nil {
			change(&in)
		}
		account, err := p.DiscoverAccount(context.Background(), in)
		wantNoStaging(t, p)
		return account, err
	}

	account, err := discover(func(in *DiscoverInput) { in.AccessToken = "at_ignored" })
	if err != nil || account.RefreshToken != "1//0gImported" || !strings.HasPrefix(account.AccessToken, "at_fresh_") ||
		account.Email != "user@example.com" || account.ProjectID != "synth-project-1" || account.PlanType != "g1-ultra-tier" {
		t.Fatalf("account %+v, %v", account, err)
	}
	if n := len(cli.Calls("refresh")); n != 1 {
		t.Fatalf("%d refreshes, want 1", n)
	}
	account, err = discover(func(in *DiscoverInput) {
		in.RefreshToken, in.AccessToken = "", "at_only"
	})
	if err != nil || account.RefreshToken != "" || account.AccessToken != "at_only" || account.Email != "" {
		t.Fatalf("access token alone: %+v, %v", account, err)
	}

	// agy caches a placeholder for an account without a project, and reports a capability where others name the tier.
	cli.Set(func(b *agytest.Behavior) { b.Project, b.Tier = "", true })
	if account, err = discover(nil); err != nil || account.ProjectID != "" || account.PlanType != "" {
		t.Fatalf("no profile: %+v, %v", account, err)
	}

	_, err = discover(func(in *DiscoverInput) { in.RefreshToken = "1//0g-revoked" })
	if ae := wantACPError(t, err, 401, "AUTH_EXPIRED"); !ae.AuthRevoked {
		t.Fatal("a revoked token is not reported as such")
	}
	_, err = discover(func(in *DiscoverInput) { in.ProxyURL = deadProxy })
	wantACPError(t, err, 502, "PROXY_UNREACHABLE")
	before := len(cli.Calls("acp"))
	_, err = discover(func(in *DiscoverInput) { in.RequireProxy = true })
	wantACPError(t, err, 502, "PROXY_UNREACHABLE")
	if len(cli.Calls("acp")) != before {
		t.Fatal("agy ran without the required proxy")
	}

	cli.Set(func(b *agytest.Behavior) {
		b.SessionError = "Authentication required"
		b.SessionLog = `E1230 10:00:00.0 1 x.go:1] HTTP 403 Forbidden: Verify your account VALIDATION_REQUIRED https://accounts.google.com/verify?x=1`
	})
	account, err = discover(nil)
	ae := wantACPError(t, err, 403, "VALIDATION_REQUIRED")
	if ae.VerifyURL != "https://accounts.google.com/verify?x=1" || account == nil || account.RefreshToken == "" || account.Email != "user@example.com" {
		t.Fatalf("verification: %+v, %+v", ae, account)
	}
}

func TestProxyTest(t *testing.T) {
	t.Parallel()
	p, cli := newOfficialPool(t)
	for proxy, want := range map[string]struct {
		status int
		reason string
	}{
		"http://ok.test:3128":     {},
		"http://auth:3128":        {502, "PROXY_AUTH_REQUIRED"},
		"http://slow:3128":        {502, "PROXY_TIMEOUT"},
		deadProxy:                 {502, "PROXY_UNREACHABLE"},
		"http://refuse:3128":      {502, "PROXY_UNREACHABLE"},
		"http://waf:3128":         {403, "WAF_BLOCKED"},
		"socks5://u:p@region:108": {403, "UNSUPPORTED_LOCATION"},
		"":                        {400, ""},
	} {
		probe, err := p.TestProxy(context.Background(), cli.Bin, proxy)
		if want.status == 0 {
			if err != nil || probe.LatencyMs < 1 || probe.StatusCode != 200 {
				t.Errorf("%s: %+v, %v", proxy, probe, err)
			}
			continue
		}
		var ae *ACPError
		if !errors.As(err, &ae) || ae.Status != want.status || ae.ReasonCode != want.reason || ae.ProxyUnreachable != (want.status == 502) {
			t.Errorf("%q: %+v, want %+v", proxy, err, want)
		}
	}
	wantNoStaging(t, p)
	if probe, err := p.TestProxy(context.Background(), cli.Bin, "http://unauthenticated:3128"); err != nil || probe.StatusCode != 401 {
		t.Errorf("refused by Google: %+v, %v", probe, err)
	}
	_, err := p.TestProxy(context.Background(), "/nonexistent/agy", "http://ok.test:3128")
	wantACPError(t, err, 503, "")
	broken := filepath.Join(t.TempDir(), "agy") // there and executable, but its interpreter is not
	agytest.WriteExecutable(t, broken, "#!/nonexistent/interpreter\n")
	_, err = p.TestProxy(context.Background(), broken, "http://ok.test:3128")
	wantACPError(t, err, 503, "")
	for _, call := range cli.Calls("usage") {
		if strings.Contains(strings.Join(call.Args, " "), "--settings") || !strings.HasPrefix(call.Home, stagingRoot(p.stateDir)) {
			t.Fatalf("call %+v", call)
		}
	}

	await, release := cli.Hold("usage")
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { await(); cancel() }()
	_, err = p.TestProxy(ctx, cli.Bin, "http://ok.test:3128")
	wantACPError(t, err, 499, "")
	wantNoStaging(t, p)
}

func TestTelemetryIsOffInTheSettingsFile(t *testing.T) {
	t.Parallel()
	home, err := PrepareAccountHome(t.TempDir(), 1, TokenSync{RefreshToken: "rt"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(home.GeminiDir, "antigravity-cli", "settings.json"))
	var settings map[string]any
	if err != nil || json.Unmarshal(raw, &settings) != nil || settings["telemetryEnabled"] != false {
		t.Fatalf("settings.json: %s, %v", raw, err)
	}
}

func officialInput(cli *agytest.CLI, accountID int64, proxy string) TurnInput {
	return TurnInput{AccountID: accountID, AgyBin: cli.Bin, ProxyURL: proxy, Model: "gemini-2.5-flash", Request: textRequest("hi"),
		Tokens: TokenSync{RefreshToken: "rt-1", AccessToken: "at-1", ExpiresAt: time.Now().Add(time.Hour)}, CredVersion: 1}
}

// Requiring a proxy ends what runs without one, in the middle of a turn, and leaves the others alone.
func TestRequireProxyEndsUnproxiedProcesses(t *testing.T) {
	t.Parallel()
	p, cli := newOfficialPool(t)
	const proxy = "http://ok.test:3128"
	for id, url := range map[int64]string{1: "", 2: proxy} {
		if _, err := p.ExecuteTurn(context.Background(), officialInput(cli, id, url), nil); err != nil {
			t.Fatal(err)
		}
	}
	await, release := cli.Hold("prompt")
	defer release()
	running, usage := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := p.ExecuteTurn(context.Background(), officialInput(cli, 1, ""), nil)
		running <- err
	}()
	await()
	awaitUsage, releaseUsage := cli.Hold("usage")
	defer releaseUsage()
	go func() {
		_, _, err := p.RunUsageCommand(context.Background(), officialInput(cli, 3, ""))
		usage <- err
	}()
	awaitUsage()

	p.SetRequireProxy(true)
	if p.HasActiveWorker(1) || !p.HasActiveWorker(2) {
		t.Fatalf("workers: unproxied %v, proxied %v", p.HasActiveWorker(1), p.HasActiveWorker(2))
	}
	if err := <-running; err == nil {
		t.Error("the unproxied turn went on")
	}
	wantACPError(t, <-usage, 502, "PROXY_UNREACHABLE")
	// A caller that still has the former settings gets nowhere either.
	_, err := p.ExecuteTurn(context.Background(), officialInput(cli, 1, ""), nil)
	wantACPError(t, err, 502, "PROXY_UNREACHABLE")
}

// Everything agy keeps on disk can be built again from the caller's credentials.
func TestLostStateDirectoryIsRebuilt(t *testing.T) {
	t.Parallel()
	p, cli := newOfficialPool(t)
	in := officialInput(cli, 1, "")
	if _, err := p.ExecuteTurn(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}
	p.RemoveAccount(1, false)
	if err := os.RemoveAll(p.stateDir); err != nil {
		t.Fatal(err)
	}
	res, err := p.ExecuteTurn(context.Background(), in, nil)
	if err != nil || res.RotatedRefresh != "" || res.AccessToken != "at-1" || res.ProjectID != "synth-project-1" || res.PlanType != "g1-ultra-tier" {
		t.Fatalf("turn: %+v, %v", res, err)
	}
	if n := len(cli.Calls("refresh")); n != 0 {
		t.Fatalf("%d refreshes although the access token was still good", n)
	}
}

// The access token agy fetched itself comes back with its expiry even when the refresh token stays the same.
func TestTurnReportsAccountState(t *testing.T) {
	t.Parallel()
	p, cli := newOfficialPool(t)
	in := officialInput(cli, 1, "")
	in.Tokens.ExpiresAt = time.Now().Add(-time.Hour)
	res, err := p.ExecuteTurn(context.Background(), in, nil)
	if err != nil || res.RotatedRefresh != "" || !strings.HasPrefix(res.AccessToken, "at_fresh_") || time.Until(res.ExpiresAt) < 30*time.Minute || res.DiscoveredEmail != "user@example.com" {
		t.Fatalf("turn: %+v, %v", res, err)
	}
	p.RemoveAccount(1, false)
	if left := p.LeftCredentials(1, "rt-1"); left.RotatedRefresh != "" || left.AccessToken != res.AccessToken {
		t.Fatalf("left %+v", left)
	}
	if left := p.LeftCredentials(1, "rt-of-somebody-else"); left != (AccountState{}) {
		t.Fatalf("left for other credentials %+v", left)
	}
}

func TestNormalizeTier(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"ultra": "g1-ultra-tier", "Pro": "g1-pro-tier", "free": "free-tier", "g1-pro-plus-tier": "g1-pro-plus-tier",
		"Google AI Ultra Lite": "g1-ultra-lite-tier", "true": "", "": "", "something else": "",
	} {
		if got := normalizeTier(raw); got != want {
			t.Errorf("%q = %q, want %q", raw, got, want)
		}
	}
}
