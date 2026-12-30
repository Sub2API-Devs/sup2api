package acp

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// LoginSessionTTL is how long a login waits for its authorization code.
	LoginSessionTTL = 10 * time.Minute

	loginPromptTimeout   = 45 * time.Second
	loginExchangeTimeout = 90 * time.Second
	loginExitGrace       = 3 * time.Second // for agy to end by itself after it has written the token
	maxLoginOutput       = 256 << 10
)

// ReasonLoginFailed marks a login that Google or agy refused, as opposed to one that could not reach Google.
const ReasonLoginFailed = "LOGIN_FAILED"

// ErrLoginSessionGone means that a login has expired, was aborted or has never been there.
var ErrLoginSessionGone = errors.New("acp: login session not found")

var (
	reSessionName  = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)
	reTerminalCode = regexp.MustCompile(`\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)
	reAuthorizeURL = regexp.MustCompile(`(https://accounts\.google\.com/[^\s"'<>]+)\s`) // the blank says that all of it is there
)

// LoginInput describes one `agy acp --login`. AccountID is the account that is authorized again, or 0.
type LoginInput struct {
	SessionID string
	AccountID int64
	AgyBin    string
	ProxyURL  string
}

// LoginPrompt is the authorization agy asks for.
type LoginPrompt struct {
	AuthorizeURL string
	State        string
	RedirectURI  string
}

// terminal is what a login process reads from and how it is waited for.
type terminal struct {
	input io.WriteCloser
	enter string // what the Enter key sends
	wait  func() error
}

// loginSession is an `agy acp --login` in its own staging home. Its context ends when the session expires, and when
// the pool shuts down, the account changes or its lack of a proxy is no longer allowed.
type loginSession struct {
	ctx      context.Context
	spec     workerSpec
	home     *AccountHome
	output   *loginOutput
	terminal *terminal
	exited   chan struct{}
	discard  func() // kills the process and deletes the home
}

// StartLoginSession starts a login and returns the authorization URL agy prints. The process then waits for
// CompleteLoginSession. ctx only bounds the start.
func (p *Pool) StartLoginSession(ctx context.Context, in LoginInput) (LoginPrompt, error) {
	if !reSessionName.MatchString(in.SessionID) {
		return LoginPrompt{}, &ACPError{Status: 400, Message: "invalid login session ID"}
	}
	s, err := p.openLogin(in)
	if err != nil {
		return LoginPrompt{}, asTurnError(ctx, err)
	}
	prompt, err := s.awaitPrompt(ctx)
	if err != nil {
		err = s.explain(ctx, err)
		s.discard()
		return LoginPrompt{}, err
	}
	p.mu.Lock()
	p.logins[in.SessionID] = s
	p.mu.Unlock()
	go func() {
		<-s.exited
		p.AbortLoginSession(in.SessionID) // unless it has been completed
	}()
	return prompt, nil
}

func (p *Pool) openLogin(in LoginInput) (*loginSession, error) {
	ttlCtx, stopTTL := context.WithTimeout(context.Background(), LoginSessionTTL)
	runCtx, finish, err := p.beginRun(ttlCtx, p.slot(in.AccountID), in.ProxyURL)
	if err != nil {
		stopTTL()
		return nil, err
	}
	home, remove, err := p.stagingHome(in.SessionID)
	if err != nil {
		finish()
		stopTTL()
		return nil, err
	}
	s := &loginSession{
		ctx:    runCtx,
		spec:   cleanSpec(TurnInput{AgyBin: in.AgyBin, ProxyURL: in.ProxyURL}),
		home:   home,
		output: &loginOutput{changed: make(chan struct{}, 1)},
		exited: make(chan struct{}),
	}
	s.discard = sync.OnceFunc(func() {
		stopTTL()
		<-s.exited
		remove()
		finish()
	})
	cmd := exec.CommandContext(runCtx, s.spec.agyBin, "acp", "--login", "--gemini-dir", home.GeminiDir, "--disable-telemetry")
	cmd.Dir = home.WorkspaceDir
	cmd.Env = BuildAccountEnv(home.HomeDir, s.spec.proxyURL, "", "", home.Profile)
	configureSubprocess(cmd)
	if s.terminal, err = startTerminal(cmd, s.output); err != nil {
		close(s.exited)
		s.discard()
		return nil, err
	}
	go func() {
		_ = s.terminal.wait()
		close(s.exited)
	}()
	return s, nil
}

func (s *loginSession) awaitPrompt(ctx context.Context) (LoginPrompt, error) {
	timeout := time.After(loginPromptTimeout)
	for {
		exited := isClosed(s.exited) // before the output is read, so that the last of it counts
		if prompt, ok := findLoginPrompt(s.output.since(0)); ok {
			return prompt, nil
		}
		if exited {
			return LoginPrompt{}, s.failure(0, "")
		}
		select {
		case <-s.output.changed:
		case <-s.exited:
		case <-timeout:
			return LoginPrompt{}, &ACPError{Status: 504, Message: "agy did not print an authorization URL in time"}
		case <-ctx.Done():
			return LoginPrompt{}, ctx.Err()
		}
	}
}

func findLoginPrompt(text string) (LoginPrompt, bool) {
	hit := reAuthorizeURL.FindStringSubmatch(text)
	if hit == nil {
		return LoginPrompt{}, false
	}
	u, err := url.Parse(hit[1])
	if err != nil {
		return LoginPrompt{}, false
	}
	prompt := LoginPrompt{AuthorizeURL: hit[1], State: u.Query().Get("state"), RedirectURI: u.Query().Get("redirect_uri")}
	return prompt, prompt.State != ""
}

// CompleteLoginSession hands the authorization code to the waiting agy and returns the account it logged in to. The
// session is over afterwards, whatever the outcome. A failure after the login comes with the account.
func (p *Pool) CompleteLoginSession(ctx context.Context, sessionID, code string) (*DiscoveredAccount, error) {
	s := p.takeLogin(sessionID)
	if s == nil {
		return nil, ErrLoginSessionGone
	}
	defer s.discard()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()

	if err := s.exchange(ctx, code); err != nil {
		return nil, s.explain(ctx, err)
	}
	account, err := discoverInHome(ctx, s.home, s.spec)
	if err != nil {
		return account, s.explain(ctx, err)
	}
	return account, nil
}

// exchange types the code and waits until agy has written the token file and exited.
func (s *loginSession) exchange(ctx context.Context, code string) error {
	ctx, cancel := context.WithTimeoutCause(ctx, loginExchangeTimeout, errLoginTimeout())
	defer cancel()
	before := s.output.size()
	if err := s.enter(ctx, code); err != nil {
		return err
	}
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		exited := isClosed(s.exited)
		if readDiskToken(s.home.HomeDir).refresh != "" {
			select {
			case <-s.exited:
			case <-time.After(loginExitGrace):
			}
			return nil
		}
		if exited {
			return s.failure(before, code)
		}
		select {
		case <-poll.C:
		case <-s.exited:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

func errLoginTimeout() *ACPError {
	return &ACPError{Status: 504, Message: "agy did not finish the login in time"}
}

// enter types a line. An agy that reads nothing blocks the write until ctx ends; the caller then discards the session,
// which closes the terminal and with it ends the write.
func (s *loginSession) enter(ctx context.Context, line string) error {
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(s.terminal.input, line+s.terminal.enter)
		written <- err
	}()
	select {
	case err := <-written:
		if isClosed(s.exited) { // what it printed says more
			return nil
		}
		return err
	case <-s.exited:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// failure explains why agy exited without a login, by what it printed after the first from bytes.
func (s *loginSession) failure(from int, code string) error {
	text := strings.TrimSpace(s.output.since(from))
	if code != "" {
		text = strings.TrimSpace(strings.ReplaceAll(text, code, ""))
	}
	found := classifyText(text, logScope{})
	if found.ProxyUnreachable || found.Status == 403 {
		return found
	}
	return &ACPError{Status: 400, ReasonCode: ReasonLoginFailed, Message: cmp.Or(clipText(text, 360), "agy ended its login without a message")}
}

// explain prefers the reason the pool had for ending the session over what the killed process looked like.
func (s *loginSession) explain(ctx context.Context, err error) error {
	if ended := endedByPool(s.ctx); ended != nil {
		return ended
	}
	if s.ctx.Err() != nil {
		return ErrLoginSessionGone
	}
	return asTurnError(ctx, err)
}

// AbortLoginSession ends a login that nobody completes. It does nothing when there is none.
func (p *Pool) AbortLoginSession(sessionID string) {
	if s := p.takeLogin(sessionID); s != nil {
		s.discard()
	}
}

func (p *Pool) takeLogin(sessionID string) *loginSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.logins[sessionID]
	delete(p.logins, sessionID)
	return s
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// loginOutput collects what a login prints.
type loginOutput struct {
	mu      sync.Mutex
	raw     []byte
	changed chan struct{}
}

func (o *loginOutput) Write(chunk []byte) (int, error) {
	o.mu.Lock()
	o.raw = append(o.raw, chunk[:min(len(chunk), maxLoginOutput-len(o.raw))]...)
	o.mu.Unlock()
	select {
	case o.changed <- struct{}{}:
	default:
	}
	return len(chunk), nil
}

func (o *loginOutput) size() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.raw)
}

// since returns the output after the first from bytes as plain text.
func (o *loginOutput) since(from int) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.ReplaceAll(reTerminalCode.ReplaceAllString(string(o.raw[from:]), ""), "\r", "")
}
