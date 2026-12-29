package acp

import (
	"strings"
	"sync"
)

// workerCreds tracks which refresh token the subprocess owns. agy may rotate it on disk at any time, while callers
// keep sending the token they read from the database before that.
type workerCreds struct {
	mu       sync.Mutex
	version  uint64
	baseline string          // the token on disk as last seen
	past     map[string]bool // tokens the subprocess has rotated away from
	revoked  bool            // the account got other credentials or was removed: the file is not this worker's anymore
	overlap  <-chan struct{} // open while a predecessor with other credentials can still write the shared token file
}

func newWorkerCreds(baseline string, version uint64) workerCreds {
	return workerCreds{version: version, baseline: strings.TrimSpace(baseline), past: make(map[string]bool)}
}

func (w *worker) revokeCredentials() {
	w.creds.mu.Lock()
	w.creds.revoked = true
	w.creds.mu.Unlock()
}

// rotatedCredentials notices a rotation on disk. It returns the current token when known, the caller's token, is one
// the subprocess has rotated away from, and the account email agy found.
func (w *worker) rotatedCredentials(known string) (rotated, email string) {
	c := &w.creds
	c.mu.Lock()
	defer c.mu.Unlock()
	return w.rotatedLocked(strings.TrimSpace(known))
}

func (w *worker) rotatedLocked(known string) (rotated, email string) {
	c := &w.creds
	if c.revoked || c.overlapping() {
		return "", ""
	}
	fresh, email := readOAuthTokenState(w.home.HomeDir, c.baseline)
	if fresh != "" {
		if known == "" {
			known = c.baseline
		}
		c.past[c.baseline] = true
		delete(c.past, fresh)
		c.baseline = fresh
	}
	if c.past[known] {
		return c.baseline, email
	}
	return "", email
}

func (c *workerCreds) overlapping() bool {
	if c.overlap == nil {
		return false
	}
	select {
	case <-c.overlap:
		c.overlap = nil
		return false
	default:
		return true
	}
}

// acceptsCredentials reports whether a turn that carries in's credentials may run on this worker. A snapshot taken
// before the subprocess rotated the token is accepted: restarting with it would kill running turns and put the dead
// token back.
func (w *worker) acceptsCredentials(in TurnInput) bool {
	rt := strings.TrimSpace(in.Tokens.RefreshToken)
	c := &w.creds
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.revoked || in.Tokens.ForceWrite {
		return false
	}
	if rt == "" {
		return true
	}
	if rt != c.baseline {
		w.rotatedLocked("")
	}
	switch {
	case rt == c.baseline:
		c.version = max(c.version, in.CredVersion)
		return true
	case in.CredVersion == c.version:
		return c.past[rt]
	default:
		return in.CredVersion < c.version
	}
}
