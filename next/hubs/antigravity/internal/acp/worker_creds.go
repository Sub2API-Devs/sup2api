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

// accountState reads what agy left on disk and notices a rotation. known is the caller's refresh token.
func (w *worker) accountState(known string) AccountState {
	c := &w.creds
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.revoked || c.overlapping() {
		return AccountState{}
	}
	disk := w.syncBaselineLocked()
	state := AccountState{DiscoveredEmail: disk.email, ProjectID: readCloudProject(w.home.HomeDir), PlanType: w.tier()}
	known = strings.TrimSpace(known)
	if c.past[known] {
		state.RotatedRefresh = c.baseline
	}
	if disk.refresh == c.baseline && (known == "" || known == c.baseline || c.past[known]) {
		state.AccessToken, state.ExpiresAt = disk.access, disk.expiry
	}
	return state
}

// syncBaselineLocked follows a rotation on disk. A retired token there was put back by someone else: no rotation.
func (w *worker) syncBaselineLocked() tokenState {
	c := &w.creds
	disk := readDiskToken(w.home.HomeDir)
	if fresh := disk.rotatedFrom(c.baseline); fresh != "" && !c.past[fresh] {
		c.past[c.baseline] = true
		c.baseline = fresh
	}
	return disk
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
// token back. One from before the account changed is not, whatever it carries. ForceWrite asks for a worker started
// after the one Google refused, so of all the calls that were refused together only the first needs a restart.
func (w *worker) acceptsCredentials(in TurnInput) bool {
	rt := strings.TrimSpace(in.Tokens.RefreshToken)
	c := &w.creds
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.revoked || (in.CredVersion > 0 && in.CredVersion < c.version) {
		return false
	}
	if in.Tokens.ForceWrite && w.id <= in.RefusedWorker {
		return false
	}
	if rt == "" {
		return true
	}
	if rt != c.baseline {
		if !c.overlapping() {
			w.syncBaselineLocked()
		}
	}
	if rt == c.baseline {
		c.version = max(c.version, in.CredVersion)
		return true
	}
	return in.CredVersion == c.version && c.past[rt]
}
