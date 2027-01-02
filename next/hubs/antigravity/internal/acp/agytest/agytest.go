// Package agytest is a stand-in for the official agy CLI: its login, its ACP server and `agy -p /usage`, with an
// account behind them that a test describes. It needs python3.
package agytest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Behavior is what the fake's Google account and network do. The fake reads it again before every step.
type Behavior struct {
	Email   string `json:"email"`
	Project string `json:"project"`
	Tier    any    `json:"tier"` // in _meta.antigravity.tier of session/new
	// Rotate, when set, is the refresh token the next refresh or login brings instead of the present one.
	Rotate string `json:"rotate"`
	// SessionLog and SessionError are what session/new writes to the log and answers. The empty error means success.
	SessionLog   string `json:"session_log"`
	SessionError string `json:"session_error"`
	PromptLog    string `json:"prompt_log"`
	PromptError  string `json:"prompt_error"`
	// Answer is the text of every model turn, in the pieces agy streams it in. $AT and $RT stand for the tokens in use.
	Answer []string `json:"answer"`
	// PromptErrorLast sends the answer first and the error after it.
	PromptErrorLast bool   `json:"prompt_error_last"`
	Usage           string `json:"usage"`
	UsageError      string `json:"usage_error"`
	LoginError      string `json:"login_error"` // printed instead of the authorization URL
}

// DefaultUsage reports 25 % used of the 5 hour window and 40 % of the weekly one.
const DefaultUsage = `{"command":{"data":{"groups":[{"displayName":"Gemini","buckets":[{"window":"5h","remainingFraction":0.75,"resetTime":"2030-12-29T20:00:00Z"},{"window":"7d","remainingFraction":0.6,"resetTime":"2031-01-05T12:34:56Z"}]}]}}}`

// CLI is one fake agy binary.
type CLI struct {
	Bin string

	t        testing.TB
	mu       sync.Mutex
	behavior Behavior
}

// Call is one thing the fake was asked to do: Kind is "acp", "login" or "usage" for a start, else the ACP method or
// "refresh" for an access token it fetched.
type Call struct {
	Kind    string   `json:"kind"`
	PID     int      `json:"pid"`
	Args    []string `json:"args"`
	Home    string   `json:"home"`
	Proxy   string   `json:"proxy"`
	Refresh string   `json:"refresh"` // the refresh token on disk
	Text    string   `json:"text"`    // the prompt
}

// New writes a fake agy for an account in good order.
func New(t testing.TB) *CLI {
	t.Helper()
	c := &CLI{t: t, Bin: filepath.Join(t.TempDir(), "agy")}
	c.behavior = Behavior{Email: "user@example.com", Project: "synth-project-1", Tier: "g1-ultra-tier", Answer: []string{"OK"}, Usage: DefaultUsage}
	c.write("", script, 0o755)
	writeLauncher(t, c.Bin)
	c.Set(func(*Behavior) {})
	return c
}

// Set changes the behavior from the next step on.
func (c *CLI) Set(change func(*Behavior)) {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	change(&c.behavior)
	raw, err := json.Marshal(c.behavior)
	if err != nil {
		c.t.Fatal(err)
	}
	c.write(".behavior", string(raw), 0o600)
}

func (c *CLI) write(suffix, content string, mode os.FileMode) {
	c.t.Helper()
	if err := writeFile(c.Bin+suffix, content, mode); err != nil {
		c.t.Fatal(err)
	}
}

// WriteExecutable puts a program at path that can be started at once, whatever other tests start meanwhile.
func WriteExecutable(t testing.TB, path, content string) {
	t.Helper()
	if err := writeFile(path, content, 0o755); err != nil {
		t.Fatal(err)
	}
	writeLauncher(t, path)
}

func writeFile(path, content string, mode os.FileMode) error {
	return writeFileBytes(path, []byte(content), mode)
}

// writeFileBytes replaces path in one step. A process forked while the file is open for writing would inherit it until
// it has started its own program, and Linux refuses to run a file that is open for writing (ETXTBSY). Forks wait for
// ForkLock.
func writeFileBytes(path string, content []byte, mode os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, content, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Hold makes the fake stop before it carries out the given kind of call. await returns once a call has got there, and
// release lets it and all later ones go on.
func (c *CLI) Hold(kind string) (await, release func()) {
	c.t.Helper()
	gate := c.Bin + ".hold-" + strings.ReplaceAll(kind, "/", "-")
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		c.t.Fatal(err)
	}
	await = func() {
		c.t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(gate + ".reached"); err == nil {
				return
			}
			if time.Now().After(deadline) {
				c.t.Fatalf("the fake agy never got to %q", kind)
			}
		}
	}
	return await, func() { _ = os.Remove(gate) }
}

// Calls returns what the fake has been asked to do so far, of the given kind.
func (c *CLI) Calls(kind string) []Call {
	c.t.Helper()
	raw, err := os.ReadFile(c.Bin + ".calls")
	if err != nil && !os.IsNotExist(err) {
		c.t.Fatal(err)
	}
	var out []Call
	for line := range strings.Lines(string(raw)) {
		var call Call
		if json.Unmarshal([]byte(line), &call) == nil && call.Kind == kind {
			out = append(out, call)
		}
	}
	return out
}
