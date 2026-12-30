package acp

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
)

// errAccountChanged refuses a call that carries the credentials or the proxy the account had before. Another try
// loads the present ones.
func errAccountChanged() *ACPError {
	return &ACPError{Status: 503, Message: "account credentials or proxy changed before ACP execution"}
}

func errPoolClosed() *ACPError {
	return &ACPError{Status: 503, Message: "ACP pool is shutting down"}
}

// accountRun is an agy process that is no worker of the pool: one that still starts, a /usage command, a login or a
// check. It may rewrite the account's token file, so it ends before the account's change is complete.
type accountRun struct {
	proxyURL string
	cancel   context.CancelCauseFunc
	done     chan struct{} // closed when the process has exited or become a worker
}

// beginRun registers a run. Call it before prepareHome, so that no change of the account can slip in between, and
// finish once the process has exited or become a worker. The context's cause is an ACPError when the pool ended the run.
func (p *Pool) beginRun(ctx context.Context, slot *accountSlot, proxyURL string) (runCtx context.Context, finish func(), err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, nil, errPoolClosed()
	}
	if err := checkRequiredProxy(p.requireProxy, proxyURL); err != nil {
		return nil, nil, err
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	run := &accountRun{proxyURL: strings.TrimSpace(proxyURL), cancel: cancel, done: make(chan struct{})}
	slot.runs[run] = struct{}{}
	return runCtx, func() {
		p.mu.Lock()
		delete(slot.runs, run)
		p.mu.Unlock()
		close(run.done)
		cancel(nil)
	}, nil
}

// endedByPool returns why the pool ended a run, or nil.
func endedByPool(runCtx context.Context) error {
	var why *ACPError
	if errors.As(context.Cause(runCtx), &why) {
		return why
	}
	return nil
}

func (s *accountSlot) runsLocked() []*accountRun { return slices.Collect(maps.Keys(s.runs)) }

func cancelRuns(runs []*accountRun, cause error) {
	for _, r := range runs {
		r.cancel(cause)
	}
}

func awaitRuns(runs []*accountRun) {
	for _, r := range runs {
		<-r.done
	}
}

// outdates reports whether the account has moved on from credential version ver; 0 is not tracked. Pool.mu is held.
func (s *accountSlot) outdates(ver uint64) bool { return ver > 0 && ver < s.minVersion }

// checkAndRecordVersion refuses a call older than what the pool knows of the account, and remembers a newer version.
// Every worker's version passed here before its start, so the check covers the current worker too.
func (p *Pool) checkAndRecordVersion(accountID int64, ver uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	slot := p.slotLocked(accountID)
	if slot.outdates(ver) {
		return errAccountChanged()
	}
	slot.minVersion = max(slot.minVersion, ver)
	return nil
}

// prepareHome writes in's credentials to the account's directory. A call that lost its race with an account change
// writes either before the present credentials or not at all.
func (p *Pool) prepareHome(slot *accountSlot, in TurnInput) (*AccountHome, error) {
	slot.files.Lock()
	defer slot.files.Unlock()
	if err := p.checkAndRecordVersion(in.AccountID, in.CredVersion); err != nil {
		return nil, err
	}
	return PrepareAccountHome(p.stateDir, in.AccountID, in.Tokens)
}

// restoreToken puts in's refresh token back after a replaced process has stopped, unless the account has changed again.
func (p *Pool) restoreToken(slot *accountSlot, homeDir string, in TurnInput) {
	slot.files.Lock()
	defer slot.files.Unlock()
	if p.checkAndRecordVersion(in.AccountID, in.CredVersion) == nil {
		restoreOAuthToken(homeDir, in.Tokens.RefreshToken)
	}
}

// RemoveAccount stops the account's workers at once, running turns included, and optionally deletes its directory.
func (p *Pool) RemoveAccount(accountID int64, deleteDir bool) {
	p.AdvanceAccount(accountID, 0, deleteDir)
}

// AdvanceAccount does what RemoveAccount does after the account got other credentials or another proxy, and from then
// on refuses every call whose CredVersion is below minVersion.
func (p *Pool) AdvanceAccount(accountID int64, minVersion uint64, deleteDir bool) {
	p.mu.Lock()
	doomed := p.takeWorkersLocked(func(w *worker) bool { return w.accountID == accountID })
	slot := p.slotLocked(accountID)
	slot.minVersion = max(slot.minVersion, minVersion)
	slot.removals++
	runs := slot.runsLocked()
	p.mu.Unlock()
	cancelRuns(runs, errAccountChanged())
	if deleteDir {
		for w := range doomed {
			w.revokeCredentials()
		}
	}
	stopAll(doomed)
	awaitRuns(runs)
	if deleteDir {
		p.wipeHome(slot, accountID)
	}
}

func (p *Pool) wipeHome(slot *accountSlot, accountID int64) {
	slot.files.Lock()
	defer slot.files.Unlock()
	_ = os.RemoveAll(AccountDir(p.stateDir, accountID))
}

// LeftCredentials returns what a stopped account's directory still holds beyond refreshToken, the token the caller has
// stored: a rotation, a newer access token, the profile. It is empty when the file belongs to other credentials.
func (p *Pool) LeftCredentials(accountID int64, refreshToken string) AccountState {
	slot := p.slot(accountID)
	slot.files.Lock()
	defer slot.files.Unlock()
	homeDir := AccountDir(p.stateDir, accountID)
	disk := readDiskToken(homeDir)
	rotated := disk.rotatedFrom(refreshToken)
	if disk.refresh == "" || (rotated != "" && !rotatedOnDisk(homeDir, refreshToken)) {
		return AccountState{}
	}
	return AccountState{RotatedRefresh: rotated, AccessToken: disk.access, ExpiresAt: disk.expiry, DiscoveredEmail: disk.email, ProjectID: readCloudProject(homeDir)}
}

// SetRequireProxy says whether agy may only run through a proxy. Switching it on ends every process that has none at
// once, running turns included. The switch and the choice of what ends are one step under Pool.mu, so a process is
// either seen here or finds the proxy required when it is about to start or to join the workers.
func (p *Pool) SetRequireProxy(required bool) {
	p.mu.Lock()
	p.requireProxy = required
	if !required {
		p.mu.Unlock()
		return
	}
	doomed := p.takeWorkersLocked(func(w *worker) bool { return w.spec.proxyURL == "" })
	var runs []*accountRun
	for _, slot := range p.slots {
		for _, run := range slot.runsLocked() {
			if run.proxyURL == "" {
				runs = append(runs, run)
			}
		}
	}
	p.mu.Unlock()
	cancelRuns(runs, errProxyRequired())
	stopAll(doomed)
	awaitRuns(runs)
}
